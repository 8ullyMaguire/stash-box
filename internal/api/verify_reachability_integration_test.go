//go:build integration

package api_test

// The reachability test for SPEC §7.24.1, and the one whose absence let the feature
// report itself complete.
//
// Every service-level gate passed while `CreateVerifyEdit` had no caller at all: no
// GraphQL mutation, no resolver, no frontend. A gate that calls the service directly
// cannot tell "the write path works" from "a curator can reach the write path", and only
// the second one is the product. These tests go through
// `resolver.Mutation()`, which is the layer where the difference is visible.
//
// The observation, in order:
//  1. a user with only the EDIT role calls verifyEdit and gets a PENDING edit back;
//  2. the assertion row does NOT exist yet;
//  3. a separate user with the VOTE role votes it through, and only then does it exist.
//
// Step 2 is the one that carries the claim. It is what makes "not publicly knowable"
// unreachable by anyone with a database handle, and it is invisible to a test that stops
// at "the mutation returned an edit".

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/models"
)

// TestVerifyEditIsReachableThroughTheApiAndLandsPending is the reachability gate.
//
// Named for what it observes rather than for the method it calls, because the previous
// generation of §7.24.1 tests all named a service method and therefore could not have
// caught its absence from the API.
func TestVerifyEditIsReachableThroughTheApiAndLandsPending(t *testing.T) {
	// The contributor has EDIT and nothing else. That is the point: §7.24.1's whole
	// claim is that a NON-moderator can assert, and a test run as admin would pass
	// against an implementation that quietly required MODERATE.
	performer, err := asAdmin(t).createTestPerformer(nil)
	require.NoError(t, err)
	// performerOutput.ID is a string, because it comes back through the GraphQL client.
	performerID := uuid.FromStringOrNil(performer.ID)
	require.NotEqual(t, uuid.Nil, performerID, "the fixture performer has a usable id")

	// The CONTRIBUTOR is an EDIT-role user and nothing more. Not asAdmin: a test run as
	// admin would pass against an implementation that quietly required MODERATE, which
	// is the one thing 7.24.1 rules out.
	//
	// The performer above is created by an admin because performerCreate needs MODIFY.
	// That is a fixture detail, not the property: what matters is that the ASSERTION
	// comes from a non-moderator, and the two actors are deliberately different people.
	contributor := asEdit(t)

	// STEP 1: reachable through the API, by a non-moderator.
	submitted, err := contributor.resolver.Mutation().VerifyEdit(contributor.ctx,
		models.VerifyUnknownInput{
			EntityType: models.TargetTypeEnumPerformer,
			EntityID:   performerID,
			Field:      "birthdate",
			Reason:     models.VerifyReasonCodeEnumNotPubliclyKnowable,
		})
	require.NoError(t, err, "verifyEdit is reachable through the API by a non-moderator")
	require.NotNil(t, submitted)

	assert.Equal(t, models.OperationEnumVerify.String(), submitted.Operation,
		"the edit that came back is a VERIFY, not a MODIFY with a flag set")
	assert.Equal(t, models.VoteStatusEnumPending.String(), submitted.Status)
	assert.False(t, submitted.Applied)
	assert.Equal(t, models.TargetTypeEnumPerformer.String(), submitted.TargetType)

	// STEP 2: nothing is in the database yet. This is the claim.
	assert.Equal(t, 0, countAssertions(t, performerID),
		"submitting must not write the assertion: an assertion a client can create "+
			"directly is the cheapest XP-per-minute farm in the system, and consensus is "+
			"the only thing standing between a curator and one")

	// STEP 3: a SEPARATE user with the VOTE role votes it through, and NOW it exists.
	//
	// A different user, not the contributor. If the same user could assert and then
	// approve, the assertion would be self-affirming and §7.24.1's no-XP rule would be
	// the only thing left between it and a farm.
	// Cast the CONFIGURABLE threshold, with a DISTINCT user per vote.
	//
	// Both halves are load-bearing, and a first version got each wrong in turn:
	//
	//   - The threshold is config.GetVoteApplicationThreshold(), which is 3 in this
	//     harness, not 1. A single accept leaves the edit PENDING, and reading that as
	//     "the reachability is broken" would have blamed the write path for the vote
	//     rule.
	//   - The SAME user voting three times counts ONCE. Measured: four accepts from one
	//     voter left vote_count at 1. A vote is a user's position, so N votes need N
	//     users -- and this is also the property that stops one curator from applying
	//     their own assertion, which is why the voters are fresh per iteration rather
	//     than the contributor.
	threshold := config.GetVoteApplicationThreshold()
	require.Positive(t, threshold, "the harness must have an application threshold")

	var applied *models.Edit
	for range threshold {
		voter := createTestUserWithRoles(t, models.RoleEnumVote)
		applied, err = voter.resolver.Mutation().EditVote(voter.ctx, models.EditVoteInput{
			ID:   submitted.ID,
			Vote: models.VoteTypeEnumAccept,
		})
		require.NoError(t, err)
		require.NotNil(t, applied)
	}
	assert.True(t, applied.Applied,
		"%d distinct accepts must carry a non-destructive edit (threshold %d)",
		threshold, threshold)

	assert.Equal(t, 1, countAssertions(t, performerID),
		"after consensus the assertion is in the database")
}

// TestTheReasonEnumIsClosedOverTheApi proves the vocabulary cannot be widened by a client.
//
// A free-text reason is the failure §7.24.1's closed vocabulary exists to prevent: the
// two codes are different facts, and "not_publicly_knowable" typed with a typo becomes a
// third meaning that suppresses nothing while reading like it worked. The refusal has to
// happen in the SERVICE, because the GraphQL enum is enforced by the generated decoder
// before the resolver is reached — which is a property of the type, and worth pinning
// separately at the layer that can actually be bypassed.
func TestTheReasonEnumIsClosedOverTheApi(t *testing.T) {
	performer, err := asAdmin(t).createTestPerformer(nil)
	require.NoError(t, err)
	performerID := uuid.FromStringOrNil(performer.ID)
	require.NotEqual(t, uuid.Nil, performerID)
	user := asEdit(t)

	_, err = user.resolver.Mutation().VerifyEdit(user.ctx, models.VerifyUnknownInput{
		EntityType: models.TargetTypeEnumPerformer,
		EntityID:   performerID,
		Field:      "ethnicity",
		// A value no member of the enum can carry.
		Reason: models.VerifyReasonCodeEnum("because_i_said_so"),
	})
	require.Error(t, err, "an unrecognised reason must be refused, not coerced")
	assert.Equal(t, 0, countAssertions(t, performerID),
		"and nothing is written: a refused assertion must not occupy the review queue")
}

// TestTheUnknownReasonIsNotSilentlyTreatedAsNotPubliclyKnowable is the half the enum
// cannot prove.
//
// The generated decoder rejects a wire value the enum does not carry, so the string above
// never reaches the resolver in production. But the resolver is callable directly — this
// test does exactly that — and the mapping from wire values to service values is a Go map
// written by hand. An unmapped key there must be a REFUSAL, not a default: defaulting to
// not_publicly_knowable would let a future enum member that nobody mapped assert "there is
// nothing here", which is the farm wearing a new hat.
func TestTheUnknownReasonIsNotSilentlyTreatedAsNotPubliclyKnowable(t *testing.T) {
	performer, err := asAdmin(t).createTestPerformer(nil)
	require.NoError(t, err)
	performerID := uuid.FromStringOrNil(performer.ID)
	require.NotEqual(t, uuid.Nil, performerID)
	user := asEdit(t)

	_, err = user.resolver.Mutation().VerifyEdit(user.ctx, models.VerifyUnknownInput{
		EntityType: models.TargetTypeEnumPerformer,
		EntityID:   performerID,
		Field:      "height",
		Reason:     models.VerifyReasonCodeEnum("NOT_YET_LOOKED_TYPO"),
	})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), models.VerifyReasonNotPubliclyKnowable,
		"the error must not claim the assertion was recorded as not-publicly-knowable")
	assert.Equal(t, 0, countAssertions(t, performerID))
}

// TestAnUnscoredFieldIsRefusedOverTheApi is the same property for the field: an
// assertion about a field the scorer does not measure suppresses nothing, and refusing it
// at the boundary keeps a pending edit nobody can apply out of the review queue.
func TestAnUnscoredFieldIsRefusedOverTheApi(t *testing.T) {
	performer, err := asAdmin(t).createTestPerformer(nil)
	require.NoError(t, err)
	performerID := uuid.FromStringOrNil(performer.ID)
	require.NotEqual(t, uuid.Nil, performerID)
	user := asEdit(t)

	_, err = user.resolver.Mutation().VerifyEdit(user.ctx, models.VerifyUnknownInput{
		EntityType: models.TargetTypeEnumPerformer,
		EntityID:   performerID,
		// "date" is a SCENE field. Asserting it about a performer would be a
		// suppression nothing ever reads.
		Field:  "date",
		Reason: models.VerifyReasonCodeEnumNotPubliclyKnowable,
	})
	require.Error(t, err, "a field this entity type does not score must be refused")
	assert.Equal(t, 0, countAssertions(t, performerID))
}

// countAssertions reads the table directly.
//
// The question every step above asks is "what does the DATABASE hold", so asking the
// service would be asking the witness. It also catches a service that returns success
// without writing, which is the shape of bug a response-shaped assertion cannot see.
func countAssertions(t *testing.T, performer uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, testutil.DB().QueryRow(context.Background(),
		`SELECT count(*) FROM field_verification_state WHERE entity_id = $1`, performer).Scan(&n))
	return n
}

// createTestUserWithRoles returns a runner for a fresh user holding exactly these roles.
//
// asEdit/asAdmin and friends are FIXED users from userDB, shared across every test in the
// package. Using one of them for the contributor and another for the voter would be two
// identities, yes, but shared state — and the contributor's assertion would be visible to
// a test that assumed a clean database. Fresh users keep the observation local.
func createTestUserWithRoles(t *testing.T, roles ...models.RoleEnum) *testRunner {
	t.Helper()
	admin := asAdmin(t)
	user, err := admin.createTestUser(nil, roles)
	require.NoError(t, err, "creating a user with roles %v", roles)
	require.NotNil(t, user)

	// createTestRunner builds the context and the auth user itself, so the runner comes
	// back ready to use; wrapping the ctx again here would be redundant.
	return createTestRunner(t, user, roles)
}
