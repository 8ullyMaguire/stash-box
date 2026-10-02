//go:build integration

package api_test

// Plan gate 9, §7.24.3: "Review-queue XP pays for the vote, not the outcome. Vote 'no' on
// an old pending edit and confirm XP was still paid."
//
// The gate names a single observation and the observation is almost embarrassingly small:
// cast a REJECT vote, see that trust was paid. What makes it worth a test is everything it
// has to be true AGAINST, because the prior implementation did not merely underpay -- it
// had no payment at all, and it had none for a reason that looked defensible.
//
// The prior state: trust was recorded only where an edit RESOLVED (ApplyEdit -> approved,
// CloseEdit -> rejected), keyed to the edit's AUTHOR. So the only trust a reviewer could
// ever earn was the trust their own vote happened to produce, and a vote disagreeing with
// the outcome earned nothing. "Reject everything" was free, and the cheapest strategy in
// the system became closing the queue with rejections. That is the farm the gate closes,
// and it is why the assertion below is on the REJECT path specifically: an accept-vote test
// passes against the old code whenever the edit goes on to be applied, which is exactly the
// half of the behaviour nobody was asking about.
//
// Each test rules out one way this could be wrong, which is why they are separate rather
// than one larger test with three assertions:
//   - reject pays                    the gate itself
//   - undecided vote pays            paying at resolution would fail this
//   - replaying one vote pays once   the dedup key; without it a retry farms 2 points each
//   - five edits pay five times      the coarse-key bug (dedup on edit id alone)
//   - abstain pays nothing           the drive-by vote
//   - a moderator's immediate does not pay   paid by role, not earned by review
//   - the weight is small             a vote must not rival a real edit
//
// VOTES GO THROUGH THE RESOLVER, matching the house pattern in
// trust_emitters_integration_test.go. Routing them through the service directly would
// repeat the mistake the verify reachability test exists to catch: a test that proves the
// write path works cannot tell a curator can REACH it, and only the second is the product.

import (
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/service/trust"
)

// newReviewer makes a fresh user with no roles and a runner to act as them.
//
// Distinct users per test rather than a shared fixture: these tests assert COUNTS on one
// account, and a shared account would let one test's vote satisfy another's assertion.
func newReviewer(t *testing.T) (uuid.UUID, *testRunner) {
	t.Helper()
	user, err := asAdmin(t).createTestUser(nil, nil)
	require.NoError(t, err)
	return user.ID, createTestRunner(t, user, nil)
}

// newPendingEdit submits an edit that is PENDING and will stay pending for the test.
//
// The default vote_application_threshold is 3, so a single vote never closes it -- which is
// what lets the undecided-vote test observe a payment with no outcome anywhere in sight.
func newPendingEdit(t *testing.T) *models.Edit {
	t.Helper()
	author, err := asAdmin(t).createTestUser(nil, nil)
	require.NoError(t, err)
	edit, err := createTestRunner(t, author, nil).createTestTagEdit(models.OperationEnumCreate, nil, nil)
	require.NoError(t, err)
	require.Equal(t, models.VoteStatusEnumPending.String(), edit.Status, "precondition: the edit is pending")
	return edit
}

// countVoteEvents counts a voter's vote_cast events for one specific edit.
//
// entity_type is 'vote', NOT 'edit', and that is asserted rather than assumed: the derived
// (edit, voter) UUID identity is the whole reason a replay is caught, so a test counting
// events for the EDIT id would pass even with a coarser dedup key than intended.
func countVoteEvents(t *testing.T, userID, editID uuid.UUID) int {
	t.Helper()
	var count int
	row := testutil.DB().QueryRow(t.Context(),
		`SELECT count(*) FROM trust_events
		 WHERE user_id = $1 AND kind = 'vote_cast'
		   AND entity_type = 'vote' AND entity_id = $2`,
		userID, voteEntity(editID, userID))
	require.NoError(t, row.Scan(&count))
	return count
}

// voteEntity mirrors edit.voteTrustEntity. Restated rather than exported because this is an
// external test package and exporting a production symbol so a test can reimplement it is
// worse than restating two lines. If the derivation changes, this test fails loudly, which
// is the correct failure mode for a test pinning an identity.
func voteEntity(editID, voterID uuid.UUID) uuid.UUID {
	return uuid.NewV5(uuid.NamespaceURL, editID.String()+":"+voterID.String())
}

// votesCast reads the rollup count for one user.
func votesCast(t *testing.T, userID uuid.UUID) int {
	t.Helper()
	totals, err := testutil.Factory().Trust().TotalsFor(t.Context(), userID)
	require.NoError(t, err)
	return totals.VotesCast
}

// TestARejectVoteStillPaysTrust is the gate.
//
// REJECT specifically, because an accept-vote test passes against the old code as long as
// the edit is applied -- the half of the behaviour nobody was asking about.
func TestARejectVoteStillPaysTrust(t *testing.T) {
	voterID, voter := newReviewer(t)
	edit := newPendingEdit(t)

	_, err := voter.resolver.Mutation().EditVote(voter.ctx, models.EditVoteInput{
		ID:   edit.ID,
		Vote: models.VoteTypeEnumReject,
	})
	require.NoError(t, err, "a reviewer rejecting a pending edit")

	assert.Equal(t, 1, votesCast(t, voterID),
		"a REJECT vote is paid, because the pay is for the JUDGEMENT")
	assert.Equal(t, 1, countVoteEvents(t, voterID, edit.ID), "exactly one vote_cast event for this vote")

	// The reviewer is not the author. Trust keyed to the edit's AUTHOR -- the old shape --
	// would show up here as the AUTHOR being paid for someone else's vote.
	require.True(t, edit.UserID.Valid, "the fixture edit has an author")
	assert.Equal(t, 0, votesCast(t, edit.UserID.UUID), "the edit's author earns nothing from a reviewer's vote")
}

// TestAVoteOnAnUndecidedEditStillPays is what separates "pay for the vote" from "pay for
// the outcome".
//
// One vote against a threshold of 3 leaves the edit PENDING and no Apply or Close is
// called, so nothing about an outcome exists. An implementation that paid where the edit
// resolves records nothing here -- and still passes every accept-vote test it happens to
// run on edits that go on to be applied.
func TestAVoteOnAnUndecidedEditStillPays(t *testing.T) {
	voterID, voter := newReviewer(t)
	edit := newPendingEdit(t)

	_, err := voter.resolver.Mutation().EditVote(voter.ctx, models.EditVoteInput{
		ID:   edit.ID,
		Vote: models.VoteTypeEnumAccept,
	})
	require.NoError(t, err)

	edited, err := testutil.Factory().Edit().FindByID(t.Context(), edit.ID)
	require.NoError(t, err)
	require.Equal(t, models.VoteStatusEnumPending.String(), edited.Status,
		"the edit is still undecided, so no outcome exists to have been paid for")

	assert.Equal(t, 1, votesCast(t, voterID),
		"an UNDECIDED vote pays -- an outcome-based reward cannot, and cannot pay for a correct rejection")
}

// TestReplayingOneVotePaysOnce pins the dedup key.
//
// This is why votes_cast is derived from (edit, voter) rather than read off the vote: with
// no exactly-once guard, a repeat request rewrites the same edit_votes row and farms 2
// points per press, with no review queue involved at all. Cheapest XP in the system,
// obtainable by holding down a button.
func TestReplayingOneVotePaysOnce(t *testing.T) {
	voterID, voter := newReviewer(t)
	edit := newPendingEdit(t)

	// The same voter, repeatedly. CreateEditVote is an UPSERT, so a repeat is not an error
	// -- which is exactly why the guard has to exist rather than relying on a rejection.
	for range 3 {
		_, err := voter.resolver.Mutation().EditVote(voter.ctx, models.EditVoteInput{
			ID:   edit.ID,
			Vote: models.VoteTypeEnumReject,
		})
		require.NoError(t, err, "a repeat vote upserts rather than failing")
	}

	assert.Equal(t, 1, votesCast(t, voterID), "one vote, one payment, however many times it is cast")
	assert.Equal(t, 1, countVoteEvents(t, voterID, edit.ID),
		"and one event, so the guard is a real dedup and not a coincidence")
}

// TestFiveVotesOnFiveEditsPayFive pins the other half of the derived key.
//
// The bug this catches is the opposite of a replay: dedup on the EDIT id alone lets a
// regular voter's first vote land and silently drops the next four. The symptom reads as
// "voting pays the first time and then stops working", which nobody would investigate as a
// key collision.
func TestFiveVotesOnFiveEditsPayFive(t *testing.T) {
	voterID, voter := newReviewer(t)

	for i := range 5 {
		edit := newPendingEdit(t)
		_, err := voter.resolver.Mutation().EditVote(voter.ctx, models.EditVoteInput{
			ID:   edit.ID,
			Vote: models.VoteTypeEnumReject,
		})
		require.NoError(t, err, "voting on edit %d", i)
	}

	assert.Equal(t, 5, votesCast(t, voterID), "each vote is a distinct piece of work and is paid separately")
}

// TestAnAbstentionPaysNothing, because the cheapest way to earn trust must not be to touch
// every pending edit and decline to opine.
//
// ABSTAIN is inert in countVotes -- it moves neither counter and cannot resolve an edit --
// so paying for it would pay for the absence of a judgement. The vote row is still written;
// the trust is what must not move.
func TestAnAbstentionPaysNothing(t *testing.T) {
	voterID, voter := newReviewer(t)
	edit := newPendingEdit(t)

	_, err := voter.resolver.Mutation().EditVote(voter.ctx, models.EditVoteInput{
		ID:   edit.ID,
		Vote: models.VoteTypeEnumAbstain,
	})
	require.NoError(t, err)

	assert.Equal(t, 0, votesCast(t, voterID),
		"an abstention is not a judgement and earns nothing, though it is still a recorded vote")
}

// TestAModeratorsImmediateDecisionPaysNothing keeps a privilege from being counted twice.
//
// Apply writes an IMMEDIATE_ACCEPT vote and then applies the edit directly, bypassing the
// tally. That is a moderator DECIDING, not a reviewer deliberating, and the actor already
// holds MODERATE. Paying the review weight on top would convert a permission into a score.
func TestAModeratorsImmediateDecisionPaysNothing(t *testing.T) {
	// The immediate paths are moderator-only, so this actor must hold the role. A roleless
	// user would fail at authorization instead, and the test would pass without ever
	// reaching the payment rule it claims to check.
	moderator, err := asAdmin(t).createTestUser(nil, nil)
	require.NoError(t, err)
	runner := createTestRunner(t, moderator, userDB.moderateRoles)

	// THE SERVICE, NOT THE RESOLVER, and deliberately: Apply and Cancel have NO GraphQL
	// mutation (MutationResolver exposes only EditVote and EditComment), so a resolver
	// call would not compile -- and this test is about the PAYMENT rule, not about whether
	// a moderator can reach it. Reachability is the verify test's job, for the write paths
	// that do have a mutation.
	edit := newPendingEdit(t)
	applied, err := testutil.Factory().Edit().Apply(runner.ctx, models.ApproveEditInput{ID: edit.ID})
	require.NoError(t, err, "a moderator applying an edit immediately")
	require.True(t, applied.Applied, "precondition: the immediate accept applied the edit")

	assert.Equal(t, 0, votesCast(t, moderator.ID),
		"an IMMEDIATE_ACCEPT is paid by holding MODERATE, so the review weight would double-count it")

	// The veto half. A moderator CANCEL is an immediate reject, and its edit is never
	// applied -- so without this the rejection path would look like a reviewer who was not
	// paid, which is the mistake gate 9 exists to prevent.
	other := newPendingEdit(t)
	_, err = testutil.Factory().Edit().Cancel(runner.ctx, models.CancelEditInput{ID: other.ID, Comment: "closing so the test can assert on the outcome"})
	require.NoError(t, err, "a moderator cancelling an edit via immediate reject")

	assert.Equal(t, 0, votesCast(t, moderator.ID), "an IMMEDIATE_REJECT is a moderator decision, not a review")
}

// TestAVoteIsWorthLessThanAnEdit pins the ratio, which is a product decision and therefore
// worth a test that states it out loud.
//
// A vote is one click. An applied edit is verified, changed the archive, and cost the
// contributor real time. If a vote were worth as much as an edit, the cheapest action in
// the system becomes the best one and curation quality follows the effort curve backwards.
func TestAVoteIsWorthLessThanAnEdit(t *testing.T) {
	voteWeight := trust.PointsPerKind[trust.KindVoteCast]
	editWeight := trust.PointsPerKind[trust.KindEditApproved]

	assert.Greater(t, voteWeight, 0,
		"a vote pays SOMETHING -- a reward of zero is not a firewall, it is a message that reviewing is worthless")
	assert.Less(t, voteWeight, editWeight,
		"and less than a real edit, or the cheapest action becomes the best one")

	// A ratio bound rather than an equality, because the exact numbers are a product
	// decision that will be argued about; what must not drift is the ordering, and a floor
	// of "several edits outweigh one vote" so a vote cannot be tuned to parity by accident.
	assert.GreaterOrEqual(t, editWeight, 3*voteWeight,
		"several applied edits should outweigh one vote, so voting stays a contribution rather than a strategy")
}
