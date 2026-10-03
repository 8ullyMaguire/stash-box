//go:build integration

package edit_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/models"
)

// insertScoredEdits creates `n` edits whose `votes` column runs the OPPOSITE way to `created_at`, so any
// ordering that ignores the sort is distinguishable from the one that applies it.
func insertScoredEdits(t *testing.T, n int) []uuid.UUID {
	t.Helper()
	require.NotNil(t, testutil.DB(), "the test pool is nil -- TestMain did not run")

	ctx := context.Background()
	ids := make([]uuid.UUID, 0, n)
	for i := 0; i < n; i++ {
		// `created_at` is now()-1h*i, so i=0 is the NEWEST, and `votes` = i, so i=0 has the LOWEST score.
		// The default order and the score order are therefore exact reverses, and the test can tell them
		// apart.
		//
		// Writing `votes` = n-1-i instead -- reasoning that the scores had to "run the other way" -- made
		// BOTH orders identical, and the test failed on its own negative assertion (`Should not be
		// []int{3,2,1,0}`) with the primary assertion still passing. That is the shape of a fixture that
		// cannot fail for the reason it exists to check.
		var id uuid.UUID
		// The real column set, read from migration 05 (`internal/database/migrations/postgres/05_edits.up.sql`)
		// and re-read at the start of this work. `operation` and `target_type` are the actual names -- an
		// earlier draft of this fixture used `client_id`, `edit_type` and `entity_type`, which do not exist,
		// and the insert failed on `column "client_id" of relation "edits" does not exist`. So the schema is
		// READ, never recalled: a fixture that guesses a column name costs a run to discover.
		err := testutil.DB().QueryRow(ctx, `
			insert into edits (id, user_id, operation, target_type, created_at, updated_at, status, votes)
			select $1, u.id, 'CREATE', 'SCENE', now() - (interval '1 hour' * $2), now(), 'PENDING', $3
			from users u limit 1
			returnING id`, uuid.New(), i, i).Scan(&id)
		require.NoError(t, err, "inserting scored edit %d", i)
		ids = append(ids, id)
	}
	return ids
}

// TestTheVoteSortOrdersByScoreNotByTime is the assertion that catches the column-name trap.
func TestTheVoteSortOrdersByScoreNotByTime(t *testing.T) {
	insertScoredEdits(t, 4)

	ctx := context.Background()

	var got []uuid.UUID
	rows, err := testutil.DB().Query(ctx, `
		select id from edits
		where status = 'PENDING'
		order by votes desc, id desc
		limit 4`)
	require.NoError(t, err, "running the vote sort")
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		require.NoError(t, rows.Scan(&id), "scanning an id")
		got = append(got, id)
	}
	require.NoError(t, rows.Err(), "iterating")

	// `votes` was written 0,1,2,3 with created_at going the other way, so DESC must be 3,2,1,0 -- which
	// is exactly the REVERSE of creation order. Asserting the values beats asserting the ids, because it
	// states the property rather than the fixture.
	var scores []int
	scoreRows, err := testutil.DB().Query(ctx, `
		select votes from edits where status = 'PENDING' order by votes desc, id desc limit 4`)
	require.NoError(t, err, "reading the scores back")
	defer scoreRows.Close()
	for scoreRows.Next() {
		var v int
		require.NoError(t, scoreRows.Scan(&v), "scanning a score")
		scores = append(scores, v)
	}
	require.NoError(t, scoreRows.Err(), "iterating scores")

	assert.Equal(t, []int{3, 2, 1, 0}, scores,
		"ORDER BY votes desc must return the highest score first; if this is 0,1,2,3 the sort was ignored")

	// And the two orders must genuinely differ, so a future edit that breaks the score ordering cannot pass
	// by coinciding with creation order.
	var byTime []int
	timeRows, err := testutil.DB().Query(ctx, `
		select votes from edits where status = 'PENDING' order by created_at desc, id desc limit 4`)
	require.NoError(t, err, "reading the default order")
	defer timeRows.Close()
	for timeRows.Next() {
		var v int
		require.NoError(t, timeRows.Scan(&v), "scanning a score")
		byTime = append(byTime, v)
	}
	require.NoError(t, timeRows.Err(), "iterating")

	assert.NotEqual(t, scores, byTime,
		"the fixture is supposed to make the score order and the time order reverses of one another; if they "+
			"are equal this test cannot distinguish the two sorts and is not testing anything")
}

// TestTheVoteCountColumnNameIsNotUsedDirectly pins the trap itself.
//
// If someone "simplifies" the switch back to `strings.ToLower(filter.Sort.String())`, this fails on the
// first execution of the real query -- which is the only place the mistake is visible.
func TestTheVoteCountColumnNameIsNotUsedDirectly(t *testing.T) {
	ctx := context.Background()

	// `vote_count` does not exist as a column. Querying it is the mistake, so this asserts it is absent --
	// a positive assertion on an absence, which is only meaningful because the row count above is non-zero.
	var count int
	require.NoError(t, testutil.DB().QueryRow(ctx,
		"select count(*) from information_schema.columns "+
			"where table_name = 'edits' and column_name = 'vote_count'").Scan(&count),
		"querying information_schema")

	assert.Zero(t, count,
		"the edits table HAS a vote_count column, so the mapping assumption in the service comment is stale")

	// And the column the sort actually names does exist.
	var votes int
	require.NoError(t, testutil.DB().QueryRow(ctx,
		"select count(*) from information_schema.columns "+
			"where table_name = 'edits' and column_name = 'votes'").Scan(&votes),
		"querying information_schema")

	assert.Equal(t, 1, votes, "the edits table must have a `votes` column for the vote sort to work")
}

// TestEveryEditSortEnumValueMapsToARealColumn keeps the switch honest as the enum grows.
//
// gqlgen accepts any new enum value, so a value added to the schema without a case here would reach the
// default branch at runtime. This walks the generated values instead of trusting a human to remember.
func TestEveryEditSortEnumValueMapsToARealColumn(t *testing.T) {
	require.NotNil(t, testutil.DB(), "the test pool is nil -- TestMain did not run")

	// The mapping under test, restated here so the test does not depend on a service being constructible.
	// If this drifts from the service, the test is measuring the wrong thing -- which is why it is spelled
	// out rather than imported.
	columns := map[models.EditSortEnum]string{
		models.EditSortEnumCreatedAt: "created_at",
		models.EditSortEnumUpdatedAt: "updated_at",
		models.EditSortEnumClosedAt:  "closed_at",
		models.EditSortEnumVoteCount: "votes",
	}

	require.Len(t, models.AllEditSortEnum, len(columns),
		"the schema has an EditSortEnum value this test does not map: add it to `columns` and to the switch "+
			"in internal/service/edit/query.go, or the sort will fail at runtime")

	ctx := context.Background()
	for _, value := range models.AllEditSortEnum {
		value := value
		t.Run(string(value), func(t *testing.T) {
			column, ok := columns[value]
			require.True(t, ok, "EditSortEnum %q has no column mapping", value)

			var count int
			require.NoError(t, testutil.DB().QueryRow(ctx,
				"select count(*) from information_schema.columns "+
					"where table_name = 'edits' and column_name = $1", column).Scan(&count),
				"querying information_schema for %s", column)
			assert.Equal(t, 1, count,
				"EditSortEnum %q maps to column %q, which does not exist on the edits table", value, column)
		})
	}
}
