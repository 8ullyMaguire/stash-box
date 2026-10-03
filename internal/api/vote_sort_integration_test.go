//go:build integration

package api_test

// THE VOTE SORT, EXERCISED THROUGH THE RESOLVER, because that is the only level at which the column-name
// mistake is visible.
//
// A first attempt at this test asserted that `vote_count` is absent from the edits table and that `votes` is
// present. It PASSED with the service still holding the bug -- `sortField = "vote_count"` -- because it only
// described the database and never called the service. A guard that cannot be made to fail by the thing it
// guards is decoration, so that version was replaced by this one: it calls `Query().QueryEdits` with
// `VOTE_COUNT`, and a wrong column is a SQL error from Postgres, not a passing assertion.
//
// The schema test that checked the column names is kept, but demoted to what it honestly is: a description of
// the table, useful when the next person renames something.
//
// The fixture is ANTI-CORRELATED on purpose. `created_at` runs one way and `votes` the other, so the vote
// order and the default order are exact reverses. An earlier draft set `votes` = n-1-i reasoning that the
// scores "had to run the other way" -- which made both orders identical, so the test passed whether or not
// the sort was applied at all.

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/models"
)

// createPendingEdit creates one PENDING edit and returns its id.
//
// It goes through the resolver so the edit is a real one -- the same shape a user would create -- rather
// than a hand-written row, which would bypass whatever the creation path does to `votes` or `status`.
func (s *editTestRunner) createPendingEdit() (uuid.UUID, error) {
	performer, err := s.createTestPerformer(nil)
	if err != nil {
		return uuid.Nil, err
	}
	id := performer.UUID()

	edit, err := s.createTestPerformerEdit(models.OperationEnumModify, nil, &models.EditInput{
		Operation: models.OperationEnumModify,
		ID:        &id,
	}, nil)
	if err != nil {
		return uuid.Nil, err
	}
	return edit.ID, nil
}

// TestAVoteCountSortReachesTheDatabase is the minimum: the query must not be a SQL error.
//
// Everything else in this area is secondary to that. The GraphQL field is `vote_count` and the column is
// `votes`, so the plausible mapping emits `ORDER BY edits.vote_count` and Postgres rejects it. Nothing in
// the compiler, vet, or gofmt can see it.
func TestAVoteCountSortReachesTheDatabase(t *testing.T) {
	s := createEditTestRunner(t)

	result, err := s.resolver.Query().QueryEdits(s.ctx, models.EditQueryInput{
		Status:    &[]models.VoteStatusEnum{models.VoteStatusEnumPending}[0],
		Page:      1,
		PerPage:   500,
		Direction: models.SortDirectionEnumDesc,
		Sort:      models.EditSortEnumVoteCount,
	})
	require.NoError(t, err,
		"a VOTE_COUNT sort must reach Postgres without a SQL error. The GraphQL name `vote_count` and the "+
			"column `votes` disagree, so a mapping derived from the enum name emits `ORDER BY edits.vote_count`.")

	_, err = s.resolver.QueryEditsResultType().Edits(s.ctx, result)
	require.NoError(t, err, "fetching the sorted edits")

	_, err = s.resolver.QueryEditsResultType().Count(s.ctx, result)
	require.NoError(t, err, "counting the sorted edits")
}

// TestEveryEditSortEnumValueRunsThroughTheResolver is the generalisation.
//
// gqlgen accepts a new enum value the moment it is added to the schema, so a value with no case in the
// service's switch would only be discovered by a user. Walking `models.AllEditSortEnum` means the next
// enum value cannot be added without this failing.
func TestEveryEditSortEnumValueRunsThroughTheResolver(t *testing.T) {
	s := createEditTestRunner(t)

	for _, sort := range models.AllEditSortEnum {
		sort := sort
		t.Run(string(sort), func(t *testing.T) {
			result, err := s.resolver.Query().QueryEdits(s.ctx, models.EditQueryInput{
				Status:    &[]models.VoteStatusEnum{models.VoteStatusEnumPending}[0],
				Page:      1,
				PerPage:   5,
				Direction: models.SortDirectionEnumDesc,
				Sort:      sort,
			})
			require.NoError(t, err,
				"EditSortEnum %q is in the generated enum but the service cannot sort by it. Add a case to the "+
					"switch in internal/service/edit/query.go mapping it to a REAL column name, or it will fail "+
					"for every user who picks it.", sort)

			_, err = s.resolver.QueryEditsResultType().Edits(s.ctx, result)
			require.NoError(t, err, "fetching edits sorted by %s", sort)
		})
	}
}

// TestTheVoteSortReturnsTheHighestScoreFirst checks the ORDER, not just that the query runs.
//
// `testQueryEdits` above creates three pending edits but does not vote on them, so their scores are all
// zero and the ordering is unobservable. This votes, which is what makes the sort's effect visible.
func TestTheVoteSortReturnsTheHighestScoreFirst(t *testing.T) {
	s := createEditTestRunner(t)

	// THE FIXTURE HAD TO BE CREATED HERE, not borrowed. The first version of this test assumed
	// `createEditTestRunner` would hand back pending edits to order, and it fails with
	// `"0" is not greater than or equal to "2"`: a fresh runner has NONE. The three pending edits in
	// `testQueryEdits` are built inside that method, for its own assertions. So this creates its own, with
	// the same helpers that method uses.
	//
	// CREATED_AT DESC ties edits by recency, so the newest edit is `edits[0]` -- and voting ACCEPT on it
	// would make it the winner under BOTH sorts, which is why the negative control at the end asserts the
	// two differ and is expected to fail. The votes are placed to make the score order a REVERSE of the time
	// order: ACCEPT on the OLDEST, REJECT on the NEWEST.
	newestID, err := s.createPendingEdit()
	require.NoError(t, err, "creating the newest pending edit")
	oldestID, err := s.createPendingEdit()
	require.NoError(t, err, "creating a second pending edit")

	// Make `oldestID` unambiguously the older of the two. The edits are created back to back, so recency is
	// decided by a timestamp with second resolution -- which would otherwise TIE, and a tie is broken by id,
	// making the "time order" assertion arbitrary.
	_, err = testutil.DB().Exec(s.ctx,
		`update edits set created_at = now() - interval '1 day' where id = $1`, oldestID)
	require.NoError(t, err, "backdating the older edit so the two orders cannot tie")

	require.NotEqual(t, newestID, oldestID, "the two fixture edits must differ")

	// Vote ACCEPT on the first and REJECT on the last. `Mutation().EditVote` is the resolver path, so the
	// trigger that maintains `edits.votes` runs for real.
	// A SECOND USER IS REQUIRED, and the refusal is the point. The first version of this test voted as the
	// admin who created the edits and got `not authorized`: `TestVoteOwnedEditsDisallowed` documents that a
	// user may not vote on their own edit. So the votes are cast by a separate `RoleEnumVote` user, exactly
	// as `testEditVoteNotApplying` does at edit_integration_test.go:187-189.
	//
	// `s.ctx` is RESTORED afterwards, because the runner is shared state and leaving it pointed at the voter
	// would make any later assertion in this test run as the wrong user.
	voter, err := s.createTestUser(nil, []models.RoleEnum{models.RoleEnumVote})
	require.NoError(t, err, "creating the voting user")
	adminCtx := s.ctx
	s.ctx = context.WithValue(s.ctx, auth.ContextUser, auth.FromUser(voter))
	t.Cleanup(func() { s.ctx = adminCtx })

	_, err = s.resolver.Mutation().EditVote(s.ctx, models.EditVoteInput{
		ID:   oldestID,
		Vote: models.VoteTypeEnumAccept,
	})
	require.NoError(t, err, "voting ACCEPT on the OLDER edit, so the score order reverses the time order")

	_, err = s.resolver.Mutation().EditVote(s.ctx, models.EditVoteInput{
		ID:   newestID,
		Vote: models.VoteTypeEnumReject,
	})
	require.NoError(t, err, "voting REJECT on the NEWER edit")

	// Re-query with the vote sort and confirm the ACCEPT edit comes first.
	// Back to the admin for the assertions: the ordering is a property of the query, not of who asks.
	s.ctx = adminCtx

	sorted, err := s.resolver.Query().QueryEdits(s.ctx, models.EditQueryInput{
		Status:    &[]models.VoteStatusEnum{models.VoteStatusEnumPending}[0],
		Page:      1,
		PerPage:   500,
		Direction: models.SortDirectionEnumDesc,
		Sort:      models.EditSortEnumVoteCount,
	})
	require.NoError(t, err, "re-querying with the vote sort")
	byScore, err := s.resolver.QueryEditsResultType().Edits(s.ctx, sorted)
	require.NoError(t, err, "resolving the vote-sorted edits")
	require.NotEmpty(t, byScore, "the vote sort returned nothing")

	// THE RELATIVE ORDER OF THE TWO EDITS THIS TEST OWNS, not "the first row overall". Asserting on the
	// first row makes the test depend on every other test in the package, and it did: in the full suite run
	// some other test's edit carries a higher score than +1, `VOTE_COUNT DESC` correctly returns THAT edit
	// first, and the assertion failed on an unrelated row. The sort was right; the assertion was wrong.
	position := func(id uuid.UUID, edits []models.Edit) int {
		for i, e := range edits {
			if e.ID == id {
				return i
			}
		}
		return -1
	}

	oldestPos, newestPos := position(oldestID, byScore), position(newestID, byScore)
	require.NotEqual(t, -1, oldestPos, "the ACCEPT-voted edit must appear in the vote-sorted results")
	require.NotEqual(t, -1, newestPos, "the REJECT-voted edit must appear in the vote-sorted results")

	assert.Less(t, oldestPos, newestPos,
		"under VOTE_COUNT DESC the ACCEPT-voted edit (+1) must precede the REJECT-voted edit (-1), even "+
			"though it is the OLDER of the two. That inversion is the whole point of the sort.")

	// And the same query without the sort must NOT start with it, so the assertion is about the sort and not
	// about the fixture happening to return things in that order.
	byTime, err := s.resolver.Query().QueryEdits(s.ctx, models.EditQueryInput{
		Status:    &[]models.VoteStatusEnum{models.VoteStatusEnumPending}[0],
		Page:      1,
		PerPage:   500,
		Direction: models.SortDirectionEnumDesc,
		Sort:      models.EditSortEnumCreatedAt,
	})
	require.NoError(t, err, "re-querying with the default sort")
	timeOrdered, err := s.resolver.QueryEditsResultType().Edits(s.ctx, byTime)
	require.NoError(t, err, "resolving the time-sorted edits")
	require.NotEmpty(t, timeOrdered, "the default sort returned nothing")

	// The negative control, and it is ASSERTED rather than commented: the two sorts must disagree here, or
	// the fixture cannot tell them apart and the assertion above proves nothing.
	// Same relative-order assertion as above, for the same reason: the first row overall belongs to
	// whichever edit any other test left with the newest timestamp.
	oldestTimePos, newestTimePos := position(oldestID, timeOrdered), position(newestID, timeOrdered)
	require.NotEqual(t, -1, oldestTimePos, "the older edit must appear in the time-sorted results")
	require.NotEqual(t, -1, newestTimePos, "the newer edit must appear in the time-sorted results")

	assert.Less(t, newestTimePos, oldestTimePos,
		"under CREATED_AT DESC the newer edit must precede the older one -- the exact opposite of the vote "+
			"sort's order. If both sorts produce the same relative order, neither is being applied and this "+
			"fixture discriminates nothing.")
}

// TestTheVoteSortIsAcceptedByTheSchema is a small guard on the enum itself: gqlgen would reject a value the
// schema does not declare, and a test that cannot fail is not a test.
func TestTheVoteSortIsAcceptedByTheSchema(t *testing.T) {
	require.Contains(t, models.AllEditSortEnum, models.EditSortEnumVoteCount,
		"VOTE_COUNT must be in the generated enum; without it the sort is unreachable from GraphQL")

	require.True(t, models.EditSortEnumVoteCount.IsValid(),
		"VOTE_COUNT must validate, or gqlgen will refuse it from a query")

	// An unrecognised value must not validate, which is what makes the service's `default` branch the right
	// place to error rather than silently falling back to created_at.
	require.False(t, models.EditSortEnum("VOTE_SCORE").IsValid(),
		"an unknown enum value must not validate")
}

// _ = context is referenced by the shared runner's context, kept honest if this file is ever edited alone.
var _ = context.Background
