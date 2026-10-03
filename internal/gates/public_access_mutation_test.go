//go:build integration

// Package gates holds mutation gates: tests that take a requirement away and require the suite to notice.
//
// A GATE MUST NOT LIVE IN THE PACKAGE IT MUTATES. `go test` runs a package's tests concurrently, so a gate
// that rewrites source on disk leaks the mutation into its own neighbours. See the package doc in
// reject_reason_mutation_test.go.
package gates_test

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

const (
	authFile = "internal/auth/authorization.go"

	// publicGrantAnchor is the anonymous-READ grant, matched exactly.
	publicGrantAnchor = `if GetCurrentUser(ctx) == nil && config.GetPublicAccess() && requiredRole == models.RoleEnumRead {`

	// publicGrantReplacement grants an anonymous caller EVERY role. The most dangerous possible widening:
	// it is what "the flag turned public" must never become. If the auth tests still pass under it, they
	// are not testing the grant.
	//
	// NOT `if true {` — that would leave the `config` and `models` imports unused and the subprocess would
	// die `[build failed]`, which this gate would report as success.
	publicGrantReplacement = `if GetCurrentUser(ctx) == nil && config.GetPublicAccess() {`
)

// The anchor check, so a reworded guard cannot leave this gate silently testing nothing.
func TestThePublicAccessAnchorIsUnchanged(t *testing.T) {
	// EMPTY IS THE PASSING CASE. `rec.messages` collects COMPLAINTS, so the anchor is intact exactly when
	// nothing was recorded. The first version asserted NotEmpty with a "not in the file" message, which
	// fails when the anchor MATCHES — the healthy case — and passes when it is missing.
	rec := &recordingTB{TB: t}
	assertPublicGrantIsUnchanged(rec, publicGrantAnchor)
	require.Empty(t, rec.messages,
		"the public-access gate's anchor no longer matches %s: %v\n"+
			"If the grant has been reworded or reformatted, THIS gate is testing nothing — it would pass "+
			"without ever widening anything. Update publicGrantAnchor in the same commit that rewords the "+
			"grant.", authFile, rec.messages)

	assert.Contains(t, readFile(t, authFile), "models.RoleEnumRead",
		"the grant must name READ explicitly: RoleEnum.Implies walks UP the ladder, so a grant expressed as "+
			"a higher role would hand out writes to anonymous callers")
}

// TestThePublicAccessGrantCanBeWidened widens the grant to every role and requires the auth tests to notice.
func TestThePublicAccessGrantCanBeWidened(t *testing.T) {
	if testing.Short() {
		t.Skip("the mutation gate recompiles the package under test; skipped under -short")
	}
	if os.Getenv("MUTATION_GATE_CHILD") == "1" {
		t.Skip("running as the mutated subprocess")
	}

	root := repoRoot(t)
	path := filepath.Join(root, authFile)

	original, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Contains(t, string(original), publicGrantAnchor,
		"the anchor does not match; refusing to mutate. See TestThePublicAccessAnchorIsUnchanged.")

	// Restore unconditionally, including on panic, so a failure mid-mutation never leaves the widened
	// grant on disk.
	defer func() {
		if werr := os.WriteFile(path, original, 0o644); werr != nil {
			t.Fatalf("CRITICAL: could not restore %s: %v — the WIDENED grant is on disk", authFile, werr)
		}
	}()

	mutated := strings.Replace(string(original), publicGrantAnchor, publicGrantReplacement, 1)
	require.NotEqual(t, mutated, string(original), "the mutation was a no-op")
	require.NoError(t, os.WriteFile(path, []byte(mutated), 0o644))

	cmd := exec.Command("go", "test", "-count=1",
		"-run", "TestAnonymousPublicAccessGrantsReadOnly|TestAnonymousReadIsRefusedWhenPublicAccessIsOff",
		"./internal/auth/")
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
	fmt.Printf("public-access gate: go test err=%v\n%s\n", runErr, tail(string(out), 20))

	assert.Error(t, runErr,
		"WIDENING THE PUBLIC-ACCESS GRANT DID NOT MAKE THE AUTH TESTS FAIL, so they do not test the grant "+
			"and this gate proves nothing.")

	// A COMPILE ERROR is not evidence. The mutation must keep the package compiling so the subprocess can
	// only fail because an assertion fired.
	assert.NotContains(t, string(out), "[build failed]",
		"the mutated package did not compile, so this run says NOTHING about the grant. The mutation must "+
			"keep the package compiling and only widen what the grant allows.")

	assert.Regexp(t, `(?m)^--- FAIL: TestAnonymous`, string(out),
		"the subprocess must fail a NAMED auth test, not merely exit non-zero")
}

// assertPublicGrantIsUnchanged is the real anchor check, so the negative control above can exercise it with
// text known to be absent.
//
// Takes testing.TB so a recordingTB can wrap it: a zero-value &testing.T{} does not record Failed() — an
// Errorf on it is attributed to no parent — so a control using one fails even when the check behaves
// correctly. Must not call Fatal/FailNow, which would abort the goroutine the control runs on.
func assertPublicGrantIsUnchanged(t testing.TB, anchor string) {
	data := readFile(t, authFile)
	if !strings.Contains(data, anchor) {
		t.Errorf("the public-access gate anchors on this exact string and it is not in %s. If the grant has "+
			"been reworded or reformatted, THIS gate is testing nothing — it would pass without ever "+
			"widening anything.\nanchor: %s", authFile, anchor)
	}
}

// readFile is unique to this gate; the tail helper it used is `tail`, shared with the #3 gate.
func readFile(t testing.TB, rel string) string {
	path := filepath.Join(repoRoot(t), rel)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Errorf("could not read %s: %v", rel, err)
		return ""
	}
	return string(data)
}
