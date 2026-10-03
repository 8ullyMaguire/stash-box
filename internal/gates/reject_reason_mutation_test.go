//go:build integration

// Package gates holds mutation gates: tests that take a requirement away and require the suite to notice.
//
// A GATE MUST NOT LIVE IN THE PACKAGE IT MUTATES.
//
// This file originally sat in `internal/api`, next to the enforcement tests it exists to protect. It
// mutates `internal/service/edit/service.go` on disk, and `go test` compiles and runs a package's tests
// concurrently — so while the gate held the guard neutered, an unrelated test in the same package compiled
// that mutated source and failed. Measured: `TestAWhitespaceOnlyCommentIsRefused` failed in the full-suite run and passed when run alone. The gate was measuring itself.
//
// From here it mutates any file in any package and spawns its own subprocess, so nothing under test shares
// its process and there is no window to collide in.
package gates_test

// THE MUTATION GATE for #3.
//
// A passing test proves the requirement is enforced. It does NOT prove the test would notice if it stopped
// being enforced — and a test that cannot be MADE TO FAIL is decoration. So this test takes the rule away
// at runtime and asserts that the test suite notices.
//
// WHAT IT DOES, concretely: it removes the required-comment guard, runs the enforcement test, and requires
// that test to FAIL. If enforcement ever regresses silently — a guard deleted, a field made nullable, a
// validation moved to a path the human branch does not take — this gate goes red rather than the suite
// quietly going green.
//
// THE MUTATION IS APPLIED IN-PLACE AND RESTORED BY DEFER. It edits the working tree during the test, which
// is why it is `-tags=integration` and not part of the normal unit run: a stray failure mid-mutation must
// never leave the guard deleted on disk. The defer writes the original bytes back unconditionally,
// including on panic, so the file is restored either way.
//
// WHY THE GUARD IS A STRING REPLACEMENT AND NOT A RECOMPILE: recompiling the package under test from
// inside the package's own test binary is not possible — the binary is already built. The guard is
// therefore mutated on disk and the re-run happens in a SUBPROCESS (`go test -run ...`) that compiles the
// mutated source. That is what makes the mutation real rather than simulated.

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stretchr/testify/require"
)

// The guard as it is written in service.go. If this string stops matching, the guard has been reworded and
// this gate is silently testing nothing — which is exactly the failure mode this whole file exists to
// prevent, so it is checked explicitly rather than assumed.
const (
	serviceFile = "internal/service/edit/service.go"

	// guardAnchor is the guard's CONDITION, matched exactly.
	//
	// THE ANCHOR IS THE CONDITION AND NOT THE `if` KEYWORD, and that is deliberate. An earlier version
	// rewrote `if strings.TrimSpace(input.Comment) == ""` to `if false`, which left the `strings` import
	// unused: the mutation subprocess died with `[build failed]` instead of failing an assertion, and the
	// gate reported green. It was green for the WRONG reason — a compile error, not a missing requirement.
	// Mutating the condition keeps the package compiling, so the subprocess can only fail because the
	// enforcement tests actually stopped passing.
	guardAnchor = `if strings.TrimSpace(input.Comment) == "" {`

	// guardReplacement is a condition that can never be true for real input, so the guard stops firing.
	//
	// NOT `== ""`. Replacing the empty string with the empty string is a NO-OP: the guard would keep
	// working, the subprocess would PASS, and this gate would go red while proving nothing — the mirror
	// image of the build-failure bug above. The sentinel contains a NUL, which cannot appear in a GraphQL
	// comment, so the branch is genuinely dead.
	guardReplacement = `if strings.TrimSpace(input.Comment) == "\x00never" {`
)

func TestTheRequiredCommentGuardIsStillThere(t *testing.T) {
	assertTheGuardIsUnchanged(t, guardAnchor)
}

// THE NEGATIVE CONTROL FOR THE ANCHOR CHECK ABOVE.
//
// This is the control that makes the anchor check trustworthy. An anchor-drift guard that has only ever
// passed is indistinguishable from one that is broken: if `assertTheGuardIsUnchanged` were to accept
// anything, this test would go on passing too, and the anchor would silently stop anchoring. So the check is
// REQUIRED to complain about text that is not in the file — including text that looks almost right, which is
// what a stray gofmt reformat or a renamed variable produces.
//
// `guardAnchor` itself is not used here: a NEGATIVELY mutated anchor is the point, and reusing the real one
// would make this a duplicate of the test above rather than a control for it.
func TestTheAnchorCheckComplainsWhenTheGuardIsReworded(t *testing.T) {
	// Each drifted anchor is the TRUE anchor with one realistic edit applied, so it is "almost right" BY
	// CONSTRUCTION rather than by my having typed something plausible. Deriving them from guardAnchor also
	// means this control cannot rot: reword the real guard and these three follow it.
	//
	// The substitutions are the three that actually happen in practice — a reformulation, a renamed
	// variable, and a reformat. Every one must be caught, because every one leaves the mutation gate
	// anchoring on text that is no longer there.
	//
	// THE FIRST VERSION OF THIS CONTROL FAILED FOR THE WRONG REASON and that is why it is written this
	// way. Its samples were hand-typed and the escaping put a literal `\n` and `\"` inside them, so the
	// check failed on text that was not plausible Go at all — not even "almost right", just nonsense. A
	// control that fails for the wrong reason is worse than one that passes for the wrong reason, because it
	// looks like evidence. Deriving the samples removes the class of bug entirely.
	drifted := []struct {
		name string
		text string
	}{
		{"reformulated", strings.Replace(guardAnchor,
			`strings.TrimSpace(input.Comment) == ""`, `len(strings.TrimSpace(input.Comment)) == 0`, 1)},
		{"renamed variable", strings.Replace(guardAnchor,
			`input.Comment`, `input.RejectionComment`, 1)},
		{"reformatted", strings.Replace(guardAnchor,
			`if strings.TrimSpace`, `if (strings.TrimSpace`, 1)},
	}

	for _, d := range drifted {
		require.NotEqual(t, guardAnchor, d.text,
			"the %s drift must actually change the anchor, or this control is vacuous", d.name)

		// A RECORDER, not a &testing.T{}.
		//
		// The zero-value testing.T was the second bug in this control: `t.Errorf` on a hand-built T is not
		// attributed to any parent, so `mock.Failed()` stayed false and the control failed even though the
		// check had complained correctly. A recorder captures what the check REPORTED, which is both
		// reliable and stronger — the message itself can be asserted on.
		rec := &recordingTB{TB: t}
		assertTheGuardIsUnchangedWith(rec, d.text)

		require.NotEmpty(t, rec.messages,
			"the anchor check accepted a drifted anchor (%s): %q. It must complain, or this gate is not "+
				"guarding anything — a reworded guard would leave it passing without ever mutating the guard.",
			d.name, d.text)
		assert.Contains(t, strings.Join(rec.messages, "\n"), "anchors on this exact string",
			"the check must complain that its ANCHOR is missing, not something else, or it would not catch "+
				"a silently reworded guard")
	}
}

func assertTheGuardIsUnchanged(t *testing.T, anchor string) {
	t.Helper()
	assertTheGuardIsUnchangedWith(t, anchor)
}

// assertTheGuardIsUnchangedWith is the real check, against a caller-supplied anchor so the negative control
// above can exercise it with text that is known to be absent.
//
// Takes testing.TB so the negative control can wrap it in a recordingTB and assert on what was reported.
// It must NOT call Fatal/FailNow: those abort the goroutine, which a recorder must not do.
func assertTheGuardIsUnchangedWith(t testing.TB, anchor string) {
	root := repoRoot(t)
	path := filepath.Join(root, serviceFile)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("could not read %s: %v", serviceFile, err)
		return
	}

	if !strings.Contains(string(data), anchor) {
		t.Errorf("the mutation gate anchors on this exact string and it is not in %s. If the guard has "+
			"been reworded or reformatted, THIS gate is testing nothing — it would silently pass without "+
			"ever removing anything. Update guardAnchor in the same commit that rewords the guard.\nanchor: %s",
			serviceFile, anchor)
	}

	if !strings.Contains(string(data), "ErrRejectionCommentRequired") {
		t.Errorf("the guard must return the named error, so a caller can distinguish 'you owe me a comment' " +
			"from a database failure")
	}
}

// TestTheRequiredCommentGuardCanBeMadeToFail removes the guard and requires the enforcement test to notice.
func TestTheRequiredCommentGuardCanBeMadeToFail(t *testing.T) {
	if testing.Short() {
		t.Skip("the mutation gate recompiles the package under test; skipped under -short")
	}
	if os.Getenv("MUTATION_GATE_CHILD") == "1" {
		t.Skip("running as the mutated subprocess")
	}

	root := repoRoot(t)
	path := filepath.Join(root, serviceFile)

	original, err := os.ReadFile(path)
	require.NoError(t, err)
	if !strings.Contains(string(original), guardAnchor) {
		t.Fatalf("the guard anchor does not match; refusing to mutate. See TestTheRequiredCommentGuardIsStillThere.")
	}

	// Restore unconditionally, including on panic, so a failure mid-mutation never leaves the guard gone.
	defer func() {
		if werr := os.WriteFile(path, original, 0o644); werr != nil {
			t.Fatalf("CRITICAL: could not restore %s: %v — the guard is deleted on disk", serviceFile, werr)
		}
	}()

	mutated := strings.Replace(string(original), guardAnchor, guardReplacement, 1)
	require.NotEqual(t, mutated, string(original), "the mutation was a no-op")
	require.NoError(t, os.WriteFile(path, []byte(mutated), 0o644))

	// Run the enforcement test against the mutated source in a subprocess, so the mutation is COMPILED
	// rather than simulated.
	cmd := exec.Command("go", "test", "-tags=integration", "-count=1",
		"-run", "TestACancelWithoutACommentIsRefused|TestAWhitespaceOnlyCommentIsRefused",
		"./internal/api/")
	cmd.Dir = root
	// AN ISOLATED DATABASE, created and dropped by the helper.
	//
	// Without this the child shared the suite's database, and its TestMain `pgDropAll` tore the schema
	// down underneath whatever ran concurrently. That produced three false failures in one session, none
	// of them related to this gate. `POSTGRES_NODROP` is not the fix: it suppresses the TEARDOWN, while
	// the startup drop still runs.
	//
	// `MUTATION_GATE_CHILD=1` is PRESERVED: the child uses it to avoid re-entering this gate, and dropping
	// it would recurse.
	cmd.Env = testutil.IsolatedChildEnv(context.Background(), t)

	out, runErr := cmd.CombinedOutput()
	fmt.Printf("mutation gate: go test err=%v\n%s\n", runErr, tail(string(out), 20))

	// The whole point: with the guard's condition neutered, those tests MUST fail.
	assert.Error(t, runErr,
		"REMOVING THE REQUIRED-COMMENT GUARD DID NOT MAKE THE ENFORCEMENT TESTS FAIL. They were passing "+
			"for some other reason, so they do not test §7.26.4 and this gate proves nothing.")

	// ...and the failure must be an ASSERTION, not a COMPILE ERROR.
	//
	// This distinction is the whole reason the mutation targets the condition rather than the `if`
	// keyword. An `if false` mutation left `strings` unused, the subprocess died with `[build failed]`,
	// and the gate reported green — it was checking that the build broke, which is unrelated to whether
	// §7.26.4 is enforced. A gate that accepts a build failure is not a gate.
	assert.NotContains(t, string(out), "[build failed]",
		"the mutated package did not compile, so this run says NOTHING about §7.26.4. The mutation must "+
			"keep the package compiling and only stop the guard from firing.")

	// ...and it must be a NAMED enforcement test, so "something failed" cannot be satisfied by a timeout,
	// a panic, or an unrelated error.
	assert.Regexp(t, `(?m)^--- FAIL: TestA(Comment|Whitespace)`, string(out),
		"the subprocess must fail a named enforcement test, not merely exit non-zero")
}

// repoRoot walks up from the test's directory until it finds go.mod. Hardcoding a relative path would make
// the gate pass or fail based on the shell's working directory.
// Takes testing.TB rather than *testing.T so the negative control can pass a recordingTB: this function is
// only ever called from the guard check, and that check must be exercisable with text known to be absent.
func repoRoot(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, dir, parent, "go.mod not found above the test directory")
		dir = parent
	}
}

func tail(s string, lines int) string {
	all := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(all) <= lines {
		return s
	}
	return "...\n" + strings.Join(all[len(all)-lines:], "\n")
}

// recordingTB wraps a testing.TB and captures Errorf instead of reporting it, so a negative control can
// assert that a check DOES complain without failing the control itself.
//
// It exists because `&testing.T{}` does not work for this: a zero-value testing.T has no parent to
// attribute an Errorf to, so `Failed()` stayed false and the control failed even though the check had
// behaved correctly. A recorder is also the stronger assertion — it checks the MESSAGE, so the control
// proves the check is complaining about a missing anchor specifically rather than merely complaining.
type recordingTB struct {
	testing.TB
	messages []string
}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

// Helper records the helper-name the caller passed, so the embedded TB's Fatal/Helper do not run against a
// nil common. Not reached by this file's checks, which only call Errorf.
func (r *recordingTB) Helper() {}
