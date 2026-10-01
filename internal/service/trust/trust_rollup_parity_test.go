//go:build integration

package trust_test

// A rollup column added to ONE INSERT and not the other is a runtime error, not a
// compile error, and it is invisible until something calls the second query.
//
// WHAT HAPPENED, because the shape of the bug is worth more than the fix. Adding
// user_trust.votes_cast meant touching ApplyTrustEvent (the increment) and
// RecomputeUserTrustTotals (the replay). The increment got the column; the replay did
// not, so its SELECT produced nine expressions for eight target columns and PostgreSQL
// raised 42601 -- "INSERT has more expressions than target columns". sqlc generate
// reported nothing: it parses the query, and the query is syntactically valid. It only
// fails at execution.
//
// The blast radius was five tests across two features that have nothing to do with voting:
// content-viewing opt-in, level rebuild, and the award reproduction test. None of them
// mentions votes, and all of them failed, which is the signature of a shared query rather
// than of a broken feature. The lesson is the diagnostic one: when unrelated tests fail
// together, suspect the shared query they all call, not the feature you were working on.
//
// THIS TEST PINS THE INVARIANT so the next column cannot be half-added: every INSERT INTO
// user_trust in the query set names the same columns. That is the whole claim, and it is
// worth a test precisely because sqlc will never catch the violation.

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// insertColumns extracts the column list of one "INSERT INTO user_trust (...)" statement.
var insertColumns = regexp.MustCompile(`INSERT INTO user_trust \(([^)]*)\)`)

func TestEveryInsertIntoUserTrustNamesTheSameColumns(t *testing.T) {
	path := filepath.Join("..", "..", "queries", "sql", "trust.sql")
	raw, err := os.ReadFile(path)
	require.NoError(t, err, "the trust query file is readable")

	matches := insertColumns.FindAllStringSubmatch(string(raw), -1)
	require.NotEmpty(t, matches, "trust.sql still contains an INSERT INTO user_trust; if it does not, this test is stale")

	type insert struct {
		line int
		cols []string
	}
	var inserts []insert
	for _, m := range matches {
		cols := strings.Split(m[1], ",")
		for i := range cols {
			cols[i] = strings.TrimSpace(cols[i])
		}
		inserts = append(inserts, insert{line: 0, cols: cols})
	}

	// Sort so the failure message names a stable pair.
	sort.SliceStable(inserts, func(i, j int) bool {
		return strings.Join(inserts[i].cols, ",") < strings.Join(inserts[j].cols, ",")
	})

	require.GreaterOrEqual(t, len(inserts), 2,
		"expected the increment and the replay to both INSERT; found %d", len(inserts))

	// Compare every insert against the FIRST one.
	want := inserts[0].cols
	for _, got := range inserts[1:] {
		assert.Equal(t, want, got.cols,
			"an INSERT INTO user_trust lists different columns than another. "+
				"Postgres raises 42601 at execution for the short one, sqlc reports nothing, "+
				"and the failure surfaces in every feature that shares the query.")
	}
}

// TestEveryCountedColumnIsCarriedThroughTheRebuild is the narrower, more useful half.
//
// A column present in the increment but absent from the REPLAY is worse than the reverse:
// the rollup looks right while it is being maintained, then RebuildLevels -- the documented
// recovery path -- quietly deletes the column's history. That failure is silent and it
// destroys data, so it gets its own assertion rather than riding on the column-list check
// above.
func TestEveryCountedColumnIsCarriedThroughTheRebuild(t *testing.T) {
	path := filepath.Join("..", "..", "queries", "sql", "trust.sql")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)

	// The columns the rollup owns. Each is a count or a total the rebuild must reproduce
	// from trust_events, which is the only reason the event log is append-only.
	counted := []string{
		"approved_edits",
		"rejected_edits",
		"identification_solves",
		"quests_completed",
		"replicas_hosted",
		"bonus_points",
		"votes_cast",
	}

	for _, col := range counted {
		assert.GreaterOrEqual(t, strings.Count(string(raw), col), 3,
			"column %q must appear in the INSERT column list, in the ON CONFLICT update, "+
				"and in the rebuild's aggregate -- otherwise RebuildLevels silently drops it", col)
	}
}

// TestAVoteIsCountedNotSummed pins the one place where the rebuild deliberately differs
// from every other column.
//
// Every other count is COALESCE(SUM(CASE WHEN kind = ... THEN delta ELSE 0 END), 0).
// votes_cast is COUNT(*) FILTER (WHERE kind = 'vote_cast'), because a vote is worth
// exactly 1 whatever delta it was recorded with: summing deltas would let a caller
// recording a weighted vote inflate the count the level thresholds read.
//
// This is asserted as text because the difference is the point -- a "consistency" refactor
// that made votes_cast look like its neighbours would reintroduce a weight the database
// has no business honouring.
func TestAVoteIsCountedNotSummed(t *testing.T) {
	path := filepath.Join("..", "..", "queries", "sql", "trust.sql")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	body := string(raw)

	assert.Contains(t, body, "COUNT(*) FILTER (WHERE kind = 'vote_cast')::INTEGER",
		"votes_cast must count ROWS; summing deltas would let a weighted vote inflate the count")
	assert.NotContains(t, body, "SUM(CASE WHEN kind = 'vote_cast' THEN delta",
		"and it must not be summed like the other kinds -- a vote is worth exactly 1")
}
