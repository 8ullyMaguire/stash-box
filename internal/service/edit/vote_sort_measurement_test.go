//go:build integration

package edit_test

// MEASUREMENT, not a feature test. It exists to answer one question with a number instead of a guess:
//
//     should `ORDER BY edits.votes` get an index?
//
// `edits.votes` is DENORMALISED -- migration 17 maintains it with an `update_vote_count()` trigger -- so a
// vote sort is a single-column sort and needs no join. What it does not have is an index: migration 32's
// `edit_status_idx` is on `status`, and nothing covers `votes`.
//
// Production cannot answer it. Measured through the live API, `queryEdits` reports count 0 for PENDING,
// ACCEPTED and REJECTED: the queue is empty, so there is no production latency to protect. Which means the
// argument for the index is entirely about FUTURE volume, and a future-volume argument is exactly the kind
// that turns into an unjustified migration when nobody checks.
//
// This test exists so the decision can be revisited against a real number rather than re-argued from memory.
//
// IT IS NOT A GATE. Nothing here asserts a threshold, deliberately: the right index for this table depends on
// how the queue is actually used, and a test that fails when a number moves would push someone to either
// change the number or delete the test. It records the number in the test log.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
)

// TestTheVoteSortScanCostIsMeasurable prints the planner's chosen plan and row count for a vote sort.
//
// `EXPLAIN (ANALYZE, COSTS OFF, FORMAT TEXT)` on the bare ordering, because the feature's query adds filters
// on top and a filtered plan is a different plan. What matters for the index decision is the UNFILTERED case:
// that is the shape that either uses an index or does a full scan, and a filter that happens to select few
// rows can hide either answer.
func TestTheVoteSortScanCostIsMeasurable(t *testing.T) {
	require.NotNil(t, testutil.DB(), "the test pool is nil -- TestMain did not run")

	ctx := context.Background()

	var rows int
	require.NoError(t, testutil.DB().QueryRow(ctx, "select count(*) from edits").Scan(&rows),
		"counting edits")
	t.Logf("EDITS ROW COUNT: %d", rows)

	var voted int
	require.NoError(t, testutil.DB().QueryRow(ctx,
		"select count(*) from edits where votes is not null and votes <> 0").Scan(&voted),
		"counting edits with a non-zero score")
	t.Logf("EDITS WITH A NON-ZERO SCORE: %d (a sort over mostly-equal values is the case an index helps least)", voted)

	// The exact ORDER BY a VOTE_COUNT sort would issue, tie-broken on id the way every other sort here is.
	rowsOut, err := testutil.DB().Query(ctx,
		"explain (analyze, costs off, format text) select id from edits order by votes desc, id desc limit 25")
	require.NoError(t, err, "explaining the vote sort")
	defer rowsOut.Close()

	t.Log("PLAN FOR ORDER BY votes DESC, id DESC LIMIT 25:")
	for rowsOut.Next() {
		var line string
		require.NoError(t, rowsOut.Scan(&line), "scanning a plan line")
		t.Logf("  %s", line)
	}
	require.NoError(t, rowsOut.Err(), "iterating the plan")

	// And the plan for the CURRENT default, as the comparison that decides whether votes is worse.
	rowsOut2, err := testutil.DB().Query(ctx,
		"explain (analyze, costs off, format text) select id from edits order by created_at desc, id desc limit 25")
	require.NoError(t, err, "explaining the default sort")
	defer rowsOut2.Close()

	t.Log("PLAN FOR THE CURRENT DEFAULT (ORDER BY created_at DESC):")
	for rowsOut2.Next() {
		var line string
		require.NoError(t, rowsOut2.Scan(&line), "scanning a plan line")
		t.Logf("  %s", line)
	}
	require.NoError(t, rowsOut2.Err(), "iterating the default plan")
}
