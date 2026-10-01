//go:build integration

package edit_test

// Gate 1 of docs/plan/phase-3a-curation-completeness.md, and the test that decides
// whether §7.24.1's central claim is true or aspirational.
//
// §7.24.1: "It is an edit, not a moderator field. It attaches to the existing
// edit/consensus machinery (internal/service/edit), not a parallel write path."
//
// The claim is written as an OBSERVATION, and the observation is about order:
//
//  1. Assert a verified-unknown as a NON-MODERATOR, through the normal submit path.
//  2. Confirm the assertion does NOT exist yet -- the edit is pending, not applied.
//  3. Vote it through.
//  4. Confirm the assertion NOW exists.
//
// If step 2 fails, the wrong write path was used, and every other property in this
// file is irrelevant: a system that writes assertions directly has made "not publicly
// knowable" available to anyone with a database handle, which is the cheapest XP-per-
// minute farm in the system and the exact thing §7.24.1 was adopted to prevent.

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/completion"
	"github.com/stashapp/stash-box/internal/service/edit"
)

// q returns a handle for direct database reads in setup and in the OBSERVATIONS.
//
// Reading the assertion table directly is the point of step 2 and step 4: "the
// assertion does not exist yet" and "it exists now" are claims about what the DATABASE
// holds, not about what a service returned. A test that asked the service whether it
// had written the row would pass against a service that lies.
func q() *queries.Queries {
	return queries.New(testutil.DB())
}

// asUser, createUser and strPtr already exist in edit_authority_integration_test.go, in
// THIS package, and are reused rather than redefined. A second asUser here collided on
// the first compile, which is the compiler doing what a shared test package is for.
//
// Note the house asUser builds &auth.AuthUser{ID: id} directly rather than going
// through auth.FromUser: roles live on the CONTEXT (ContextRoles), not on the AuthUser,
// so there is nothing for a constructor to derive.

func newPerformer(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := q().CreatePerformer(context.Background(), queries.CreatePerformerParams{
		ID:   id,
		Name: "Subject " + id.String(),
	})
	require.NoError(t, err, "creating the performer under test")

	// An alias so the performer earns weight: `name` carries weight 0 by design, so a
	// performer with only a name scores 0 and no score comparison can fail.
	_, err = testutil.DB().Exec(context.Background(),
		`INSERT INTO performer_aliases (performer_id, alias) VALUES ($1, $2)`,
		id, "Alias "+id.String())
	require.NoError(t, err, "giving the fixture an alias so it earns weight")
	return id
}

// assertionExists is the observation. One row, or none.
func assertionExists(t *testing.T, entityID uuid.UUID, field string) bool {
	t.Helper()
	// entity_type is LOWERCASE here, matching what the processor stores and what
	// 77_add_elo_ratings seeds. The edit's own target_type is "PERFORMER" -- a
	// different column with a different vocabulary, and querying this one with the
	// edit's spelling is a first version's bug that reported "the assertion does not
	// exist" about a row that was there.
	var n int
	err := testutil.DB().QueryRow(context.Background(),
		`SELECT count(*) FROM field_verification_state
		  WHERE entity_type = 'performer' AND entity_id = $1 AND field = $2`,
		entityID, "performer."+field).Scan(&n)
	require.NoError(t, err)
	return n > 0
}

// TestAVerifiedUnknownEditLandsPendingAndOnlyThenApplies is Gate 1.
//
// The name states the observation rather than the intent: it lands PENDING, and only
// then applies. An assertion that existed at submit time would fail step 2 and the rest
// of the test would be theatre.
func TestAVerifiedUnknownEditLandsPendingAndOnlyThenApplies(t *testing.T) {
	svc := testutil.Factory().Edit()

	contributor := createUser(t)
	performer := newPerformer(t)
	ctx := asUser(context.Background(), contributor)

	submitted, err := svc.CreateVerifyEdit(ctx, models.VerifyEditInput{
		EntityType: "performer",
		EntityID:   performer,
		Field:      string(completion.FieldBirthdate),
		ReasonCode: models.VerifyReasonNotPubliclyKnowable,
		Comment:    strPtr("The performer has never been born on the record; there is no such date."),
	})
	require.NoError(t, err, "submitting the assertion through the normal edit path")

	// STEP 2: it is an EDIT, so nothing is in the database yet.
	assert.Equal(t, models.VoteStatusEnumPending.String(), submitted.Status,
		"a freshly submitted edit is pending")
	assert.Equal(t, models.OperationEnumVerify.String(), submitted.Operation,
		"and its operation is VERIFY")
	assert.False(t, submitted.Applied,
		"not applied on submission -- that is the whole claim of 7.24.1")
	assert.False(t, assertionExists(t, performer, "birthdate"),
		"the assertion must NOT exist before the edit is voted on. If it does, the "+
			"write path bypassed consensus, and an assertion anyone could write directly "+
			"is the cheapest XP-per-minute farm in the system.")

	// The assertion's AUTHOR is the contributor, from the edit's own user_id.
	author, err := q().GetEditTargetID(context.Background(), submitted.ID)
	require.NoError(t, err)
	require.NotNil(t, author.ID, "the edit records what entity it is about")

	// STEP 3: vote it through, then apply.
	voter := createUser(t)
	voteCtx := asUser(context.Background(), voter)

	_, err = svc.CreateVote(voteCtx, models.EditVoteInput{
		ID:   submitted.ID,
		Vote: models.VoteTypeEnumAccept,
	})
	require.NoError(t, err, "a second curator voting to accept")

	applied, err := svc.Apply(voteCtx, models.ApproveEditInput{ID: submitted.ID})
	require.NoError(t, err, "applying the accepted edit")
	assert.True(t, applied.Applied, "the edit is applied")

	// STEP 4: NOW the assertion exists.
	assert.True(t, assertionExists(t, performer, "birthdate"),
		"after consensus the assertion is in the database")

	// And it suppresses the gap, which is the payoff that makes the whole path worth
	// having: read through the service, not through the table.
	scored, err := testutil.Factory().Completion().PerformerWithVerifications(context.Background(), performer)
	require.NoError(t, err)
	assert.NotContains(t, scored.Missing, completion.FieldBirthdate,
		"the voted-through assertion suppresses its gap")
	assert.NotEmpty(t, scored.Assertions)
	assert.Equal(t, contributor, scored.Assertions[0].AssertedBy,
		"attributed to the CONTRIBUTOR, not to whoever closed the vote")
}

// TestTheAssertionIsAttributedToTheContributorNotTheVoter is the same property stated
// as its own test, because it is the one that fails silently.
//
// If asserted_by came from the current user at apply time, every assertion in the
// instance would be attributed to whoever happened to press apply — and §7.24.1's "no XP
// for asserting one on an entity you just edited" would then be enforced against the
// wrong person, which is the same person the farm needs to be blocked.
func TestTheAssertionIsAttributedToTheContributorNotTheVoter(t *testing.T) {
	svc := testutil.Factory().Edit()

	contributor := createUser(t)
	voter := createUser(t)
	performer := newPerformer(t)

	submitted, err := svc.CreateVerifyEdit(asUser(context.Background(), contributor), models.VerifyEditInput{
		EntityType: "performer",
		EntityID:   performer,
		Field:      string(completion.FieldEthnicity),
		ReasonCode: models.VerifyReasonNotPubliclyKnowable,
	})
	require.NoError(t, err)

	_, err = svc.CreateVote(asUser(context.Background(), voter), models.EditVoteInput{
		ID:   submitted.ID,
		Vote: models.VoteTypeEnumAccept,
	})
	require.NoError(t, err)
	_, err = svc.Apply(asUser(context.Background(), voter), models.ApproveEditInput{ID: submitted.ID})
	require.NoError(t, err)

	var assertedBy uuid.UUID
	err = testutil.DB().QueryRow(context.Background(),
		`SELECT asserted_by FROM field_verification_state WHERE entity_id = $1`, performer).Scan(&assertedBy)
	require.NoError(t, err)

	assert.Equal(t, contributor, assertedBy,
		"the assertion belongs to the person who made it, not the person who applied it")
	assert.NotEqual(t, voter, assertedBy)
}

// TestAVerifyEditWithNoAuthorIsRefused covers the deleted-contributor case. edits.user_id
// is nullable (ON DELETE SET NULL), and an assertion with no author is unverifiable and
// unappealable — which would hollow out the trust-level adaptation §7.24.1 is built on.
func TestAVerifyEditWithNoAuthorIsRefused(t *testing.T) {
	svc := testutil.Factory().Edit()
	performer := newPerformer(t)

	submitted, err := svc.CreateVerifyEdit(asUser(context.Background(), createUser(t)), models.VerifyEditInput{
		EntityType: "performer",
		EntityID:   performer,
		Field:      string(completion.FieldCountry),
		ReasonCode: models.VerifyReasonNotPubliclyKnowable,
	})
	require.NoError(t, err)

	// Detach the author, exactly as ON DELETE SET NULL would.
	_, err = testutil.DB().Exec(context.Background(),
		`UPDATE edits SET user_id = NULL WHERE id = $1`, submitted.ID)
	require.NoError(t, err, "detaching the edit's author")

	voter := createUser(t)
	voteCtx := asUser(context.Background(), voter)
	_, err = svc.CreateVote(voteCtx, models.EditVoteInput{
		ID: submitted.ID, Vote: models.VoteTypeEnumAccept,
	})
	require.NoError(t, err)

	// Apply does NOT return the apply error: it writes it into a modbot comment and
	// returns the updated edit with Applied=false. A first version of this test asserted
	// on the returned error, which was nil, and so passed vacuously -- while the real
	// question, whether an authorless assertion reached the database, went unasked.
	//
	// The observation is therefore the ROW, which is what Gate 1's step 2 already
	// established is the honest thing to assert on.
	applied, err := svc.Apply(voteCtx, models.ApproveEditInput{ID: submitted.ID})
	require.NoError(t, err, "Apply itself does not fail; the apply does")
	assert.False(t, applied.Applied,
		"an edit with no author must not apply: nobody can be held to the assertion")
	assert.False(t, assertionExists(t, performer, "country"),
		"so no assertion is in the database -- an unverifiable, unappealable claim is "+
			"exactly what 7.24.1's trust-level adaptation exists to prevent")
}

// TestAnUnscoredFieldIsRefusedBeforeAnyEditExists is the "no pending edit nobody can
// apply" guard. The request must fail, not create an edit that sits in the review queue
// while its author waits on a vote that will never resolve.
func TestAnUnscoredFieldIsRefusedBeforeAnyEditExists(t *testing.T) {
	svc := testutil.Factory().Edit()
	performer := newPerformer(t)

	before := countEdits(t)

	_, err := svc.CreateVerifyEdit(asUser(context.Background(), createUser(t)), models.VerifyEditInput{
		EntityType: "performer",
		EntityID:   performer,
		// FieldDate is a SCENE field. Asserting it about a performer would be a
		// suppression nothing ever reads.
		Field:      string(completion.FieldDate),
		ReasonCode: models.VerifyReasonNotPubliclyKnowable,
	})
	require.Error(t, err, "a field the scorer does not measure must be refused")
	assert.ErrorIs(t, err, edit.ErrVerifyEditFieldNotScored)

	assert.Equal(t, before, countEdits(t),
		"and NO edit row was written: a refused assertion must not occupy the review queue")
}

// TestAnUnknownReasonCodeIsRefused covers §7.24.1's "a free-text reason collapses them",
// from the schema's side: the vocabulary is closed, so a typo cannot become a third
// meaning that suppresses nothing and reads like it worked.
func TestAnUnknownReasonCodeIsRefused(t *testing.T) {
	svc := testutil.Factory().Edit()
	performer := newPerformer(t)

	before := countEdits(t)
	_, err := svc.CreateVerifyEdit(asUser(context.Background(), createUser(t)), models.VerifyEditInput{
		EntityType: "performer",
		EntityID:   performer,
		Field:      string(completion.FieldHeight),
		ReasonCode: "because_i_said_so",
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, edit.ErrVerifyEditUnknownReasonCode)
	assert.Equal(t, before, countEdits(t))
}

// TestNotYetLookedSurvivesTheWholeConsensusPath is Gate 2's DB half again, at the level
// it actually matters: the reason code must survive submit → pending → vote → apply
// unmangled. A path that defaulted it to not_publicly_knowable would make every
// "nobody has looked" assertion suppress its gap, which is the farm §7.24.1 refuses.
func TestNotYetLookedSurvivesTheWholeConsensusPath(t *testing.T) {
	svc := testutil.Factory().Edit()

	contributor := createUser(t)
	voter := createUser(t)
	performer := newPerformer(t)

	submitted, err := svc.CreateVerifyEdit(asUser(context.Background(), contributor), models.VerifyEditInput{
		EntityType: "performer",
		EntityID:   performer,
		Field:      string(completion.FieldHairColor),
		ReasonCode: models.VerifyReasonNotYetLooked,
	})
	require.NoError(t, err)

	voteCtx := asUser(context.Background(), voter)
	_, err = svc.CreateVote(voteCtx, models.EditVoteInput{
		ID: submitted.ID, Vote: models.VoteTypeEnumAccept,
	})
	require.NoError(t, err)
	_, err = svc.Apply(voteCtx, models.ApproveEditInput{ID: submitted.ID})
	require.NoError(t, err)

	var reason string
	err = testutil.DB().QueryRow(context.Background(),
		`SELECT reason_code FROM field_verification_state WHERE entity_id = $1`, performer).Scan(&reason)
	require.NoError(t, err)
	assert.Equal(t, models.VerifyReasonNotYetLooked, reason,
		"the reason code survives the whole path unmangled")

	scored, err := testutil.Factory().Completion().PerformerWithVerifications(context.Background(), performer)
	require.NoError(t, err)
	assert.Contains(t, scored.Missing, completion.FieldHairColor,
		"'nobody has looked' does not suppress: the gap stays and stays farmable")
	assert.Contains(t, scored.Unsuppressed, completion.FieldHairColor)
}

func countEdits(t *testing.T) int {
	t.Helper()
	var n int
	require.NoError(t, testutil.DB().QueryRow(context.Background(),
		`SELECT count(*) FROM edits`).Scan(&n))
	return n
}
