//go:build integration

package api_test

// THE CLASS TEST: no service query file may dereference the current user without a nil guard.
//
// WHY A SHAPE TEST RATHER THAN FOUR MORE BEHAVIOUR TESTS. Four separate anonymous panics were found and fixed
// here -- `scene.QueryForPerformer`, `edit.QueryCount`, `performer.Query`, `studio.Query` -- and EVERY ONE was
// found by probing the live server, not by reading the code:
//
//     curl .../graphql -d '{"query":"{ queryPerformers(input: {per_page: 2}) { performers { id } } }"}'
//     -> Internal system error. Error <runtime error: invalid memory address or nil pointer dereference>
//
// Two earlier grep-based sweeps declared the remaining sites safe, reasoning that they sat behind mutation
// directives. Both were wrong, twice over. A grep that finds a pattern cannot tell whether the code path is
// reachable; only execution can, and sweeping 61 READ queries is cheap next to a production panic.
//
// So this asserts the invariant over the FILES, which is what makes the next occurrence cheap to catch: it
// fires the moment an unguarded site is written, including one with no test at all. The cost is that it is a
// PROXY rather than the thing itself, which is stated here rather than glossed. The behavioural proof is the
// anonymous probe suite in this same package.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// serviceDir is scanned relative to internal/api, where this test lives.
const serviceDir = "../service"

// The two halves of the defect, and the one thing that prevents it.
var (
	// `user := auth.GetCurrentUser(ctx)` -- binds a pointer that is NIL for an anonymous request.
	currentUserAssignment = regexp.MustCompile(`(\w+)\s*:=\s*auth\.GetCurrentUser\(ctx\)`)

	// `ident.Field` -- any use of that pointer, including the fatal one.
	pointerUse = regexp.MustCompile(`\b%s\.[A-Z]`)

	// `ident != nil` -- the only thing that makes the dereference safe.
	nilGuard = regexp.MustCompile(`\b%s\s*(!=|==)\s*nil`)
)

// A guard is only meaningful within the function that needed it. Twenty-five lines is generous enough to cover
// one and cannot be satisfied by a guard in the NEXT function, which a smaller window would allow.
const guardWindowLines = 25

// TestNoServiceQueryDereferencesTheCurrentUserWithoutANilGuard walks every `internal/service/*/query.go`.
//
// The pattern is built PER IDENTIFIER and then matched against the window. That order matters: matching the raw
// `pointerUse` (which still contains a literal `%s`) against the window would search for a percent sign, find
// nothing, and pass forever -- a check that reports success while examining nothing.
func TestNoServiceQueryDereferencesTheCurrentUserWithoutANilGuard(t *testing.T) {
	files := serviceQueryFiles(t)

	var offenders []string
	checked := 0

	for _, f := range files {
		lines := readLines(t, f)

		for i, line := range lines {
			m := currentUserAssignment.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			checked++
			ident := m[1]

			// SKIP THE INLINE-GUARD FORM. `if user := auth.GetCurrentUser(ctx); user != nil {` puts the guard on
			// the SAME LINE as the assignment, so the 25-line window BELOW it contains no `user != nil` and the
			// window test would judge it unguarded. Without this skip the first run of this test reported six
			// offenders and every one of them was a correctly guarded site -- a check that manufactures false
			// alarms trains people to ignore it, which is worse than having no check.
			if regexp.MustCompile(fmt.Sprintf(nilGuard.String(), ident)).MatchString(line) {
				continue
			}

			window := strings.Join(lines[i+1:windowEnd(i+1, guardWindowLines, len(lines))], "\n")

			derefs := regexp.MustCompile(fmt.Sprintf(pointerUse.String(), ident)).MatchString(window)
			if !derefs {
				continue // assigned but never dereferenced: nothing to guard.
			}
			if regexp.MustCompile(fmt.Sprintf(nilGuard.String(), ident)).MatchString(window) {
				continue // guarded.
			}

			offenders = append(offenders, fmt.Sprintf("%s:%d  %s  -- dereferences %s with no nil guard",
				filepath.Base(filepath.Dir(f)), i+1, strings.TrimSpace(line), ident))
		}
	}

	// Asserted so a future edit that breaks the regex reports as "the check stopped working" rather than as
	// "no problems found", which would read as good news.
	assert.NotZero(t, checked,
		"no `auth.GetCurrentUser` assignments matched in %d files, so the pattern is stale and this test is "+
			"checking nothing. Update the regex rather than trusting the empty result.", len(files))

	assert.Empty(t, offenders,
		"UNGUARDED CURRENT-USER DEREFERENCES. Each one panics on an anonymous request once public_access is "+
			"on, and each was found by probing the live server rather than by reading the code. If a site is "+
			"added deliberately, say so in a comment naming the anonymous case.\n  %s",
		strings.Join(offenders, "\n  "))
}

// TestAGuardNeverAssignsTheVariableItGuardsFromItself guards against a specific near-miss that happened here.
//
// A script that rewrote `user.ID` to `userID` ALSO rewrote the line inside the guard, producing:
//
//	userID := uuid.Nil
//	if user := auth.GetCurrentUser(ctx); user != nil {
//	    userID = userID      // defeats the entire fix, and still compiles
//	}
//
// The full suite passed. `go vet` caught it, as a self-assignment -- too close to call, because a guard that
// does nothing is indistinguishable from a guard that works right up until the anonymous request arrives. The
// nil-guard invariant above was SATISFIED by that code, because `user != nil` really was there.
//
// So this asserts the property the other one cannot see: inside a current-user guard, the value assigned must
// come from the checked pointer rather than from the variable being initialised. It turns a vet warning into a
// test failure, on the grounds that a vet warning is only read by whoever happens to run vet.
func TestAGuardNeverAssignsTheVariableItGuardsFromItself(t *testing.T) {
	files := serviceQueryFiles(t)

	// `if user := auth.GetCurrentUser(ctx); user != nil {` -- the guard's own shape.
	//
	// NO BACKREFERENCE. The obvious pattern writes `\1` to require the SAME identifier twice, which Go's RE2
	// rejects outright ("invalid escape sequence") -- MustCompile then PANICS before a single file is read, so
	// the test could never pass and did not. The identifier is captured and checked for a nil guard
	// separately, which is the same two-step the scanner above already uses.
	guardStart := regexp.MustCompile(`if (\w+)\s*:=\s*auth\.GetCurrentUser\(ctx\);`)

	var offenders []string

	for _, f := range files {
		lines := readLines(t, f)
		for i, line := range lines {
			m := guardStart.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			ptr := m[1]

			// The inline guard must actually be there. Without a backreference this is a separate check, and it
			// is also STRICTER: it requires the guard on the same line, which is the only place it counts.
			if !regexp.MustCompile(fmt.Sprintf(nilGuard.String(), ptr)).MatchString(line) {
				continue
			}

			// NO BACKREFERENCE HERE EITHER. `(\w+)\s*=\s*\1` is the obvious way to spot `x = x`, and Go's RE2
			// rejects it exactly as it rejected the one above -- MustCompile panics before any comparison runs.
			// Both sides are captured and compared in Go instead, which is the same check without the feature.
			assignment := regexp.MustCompile(`^\s*(\w+)\s*=\s*(\w+)\s*$`)

			for j := i + 1; j < windowEnd(i+1, 8, len(lines)); j++ {
				text := strings.TrimSpace(lines[j])
				am := assignment.FindStringSubmatch(text)
				if am == nil {
					continue
				}
				if am[1] != am[2] {
					continue // a real assignment, not a self-assignment.
				}
				offenders = append(offenders, fmt.Sprintf("%s:%d  %s  -- inside the guard for %q",
					f, j+1, text, ptr))
			}
		}
	}

	assert.Empty(t, offenders,
		"SELF-ASSIGNMENTS INSIDE A CURRENT-USER GUARD. `x = x` compiles, passes every test, and makes the "+
			"guard do nothing -- so the anonymous panic the guard was added for comes back, undetected, while "+
			"the nil-guard test above still passes. `go vet` reports these too; a test is here because a vet "+
			"warning is only read by whoever happens to run vet.\n  %s",
		strings.Join(offenders, "\n  "))
}

// serviceQueryFiles globs the files under test, and requires that it found some.
//
// The non-empty requirement is not defensive boilerplate. A glob that silently matched nothing would make both
// tests above pass while checking zero files -- the exact failure mode this file exists to prevent elsewhere.
func serviceQueryFiles(t *testing.T) []string {
	t.Helper()

	files, err := filepath.Glob(filepath.Join(serviceDir, "*", "query.go"))
	require.NoError(t, err, "globbing service query files")
	require.NotEmpty(t, files,
		"no files matched %s -- the glob is wrong, so every assertion below would pass while checking "+
			"nothing", filepath.Join(serviceDir, "*", "query.go"))

	return files
}

// readLines returns the file's lines, failing the test if it cannot be read rather than returning nil -- a nil
// slice would make every scanner below quietly examine no lines.
func readLines(t *testing.T, path string) []string {
	t.Helper()

	b, err := os.ReadFile(path)
	require.NoError(t, err, "reading %s", path)

	return strings.Split(string(b), "\n")
}

// windowEnd is `start + n` clamped to a slice length. Written out so the scanners above read as "the next N
// lines" instead of as inline arithmetic.
func windowEnd(start, n, limit int) int {
	end := start + n
	if end > limit {
		return limit
	}
	return end
}
