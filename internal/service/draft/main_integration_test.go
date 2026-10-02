//go:build integration

package draft_test

import (
	"testing"

	"github.com/stashapp/stash-box/internal/database/testutil"
)

// TestMain brings up the test database, which `testutil.DB()` returns nil without.
//
// My first run panicked in `seedUser` on a nil pool rather than failing an assertion, which is worth
// recording: the tests LOOKED like they exercised autosave but exercised nothing at all, and a
// nil-pool panic is the one failure a reader skims past. A `require.NotNil(t, testutil.DB())` in a
// helper would have turned that into an honest failure naming the cause.
//
// No os.Exit here, and that is not a style preference. An exit code invented here overrides the one
// `m.Run()` produces, so a broken suite reports itself green — which is exactly what happened on the
// first attempt: every test "passed" because the process exited 0. Every other integration package in
// this repo is these two lines.
func TestMain(m *testing.M) {
	testutil.TestWithDatabase(m, nil)
}
