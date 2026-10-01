//go:build integration

package award_test

// Plan gates 7 and 8, and the two rows §7.24.3 marks "new rule":
//
//	gate 7: "The bounty generator does not exist. `100_bounty_pricing_audit` must have a
//	 row per authored bounty with a `suggested_price` and `final_price`; a row whose
//	 `authored_by` is NULL fails the build. (Firewall: a bounty needs a promisor.)"
//	gate 8: "Diminishing returns hold. Two users complete the same (entity, field) gap;
//	 confirm the second payout is strictly less than the first."
//
// Gate 7 is misnamed in the plan -- there IS no generator and this change does not add one
// -- so what is actually asserted is the sentence after the name: the audit row exists per
// bounty, carries both prices, and cannot exist without an author.

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/award"
	"github.com/stashapp/stash-box/internal/service/trust"
)

func TestMain(m *testing.M) {
	testutil.TestWithDatabase(m, nil)
}

func q() *queries.Queries { return queries.New(testutil.DB()) }

func newCurator(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := testutil.DB().Exec(context.Background(),
		`INSERT INTO users (id, name, password_hash, email, api_key,
		                    last_api_call, created_at, updated_at)
		 VALUES ($1, $2, 'x', $3, $4, now(), now(), now())`,
		id, "t-"+id.String(), id.String()+"@example.org", "k-"+id.String())
	require.NoError(t, err)
	return id
}

func newEntity(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := testutil.DB().Exec(context.Background(),
		`INSERT INTO performers (id, name, created_at, updated_at) VALUES ($1, $2, now(), now())`,
		id, "performer-"+id.String()[:8])
	require.NoError(t, err)
	return id
}

func ref(entity uuid.UUID, field string) award.FieldRef {
	return award.FieldRef{EntityType: "performer", EntityID: entity, Field: field}
}

// TestDiminishingReturnsHold is gate 8 proper: two users, one (entity, field), and the
// second payout is STRICTLY less than the first.
func TestDiminishingReturnsHold(t *testing.T) {
	ctx := context.Background()
	entity := newEntity(t)
	tiers := award.NewTiers(q())
	target := ref(entity, "performer.birthdate")

	const base = 20 // pointsPerQuestCompleted, the value of a quest with no bounty
	first, err := tiers.Next(ctx, target)
	require.NoError(t, err)
	firstPayout := award.PayoutFor(base, first.Multiplier)

	_, err = tiers.Record(ctx, target, newCurator(t))
	require.NoError(t, err)

	second, err := tiers.Next(ctx, target)
	require.NoError(t, err)
	secondPayout := award.PayoutFor(base, second.Multiplier)

	assert.Less(t, secondPayout, firstPayout,
		"the second curator to fill this field must be paid strictly less than the first")
	assert.Equal(t, 1, first.Tier)
	assert.Equal(t, 2, second.Tier)
}

// TestTheCurveIsStrictlyDecreasingAllTheWayDown
//
// The gate above checks ONE step, which a curve could satisfy while rising at tier 3. This
// asserts the whole curve, because "diminishing returns" is a property of the sequence and
// not of its first two terms.
func TestTheCurveIsStrictlyDecreasingAllTheWayDown(t *testing.T) {
	require.NotEmpty(t, award.MultiplierPerTier)
	for i := 1; i < len(award.MultiplierPerTier); i++ {
		assert.Less(t, award.MultiplierPerTier[i], award.MultiplierPerTier[i-1],
			"tier %d must be worth strictly less than tier %d", i+1, i)
	}
	// And it reaches zero: a filled field has no more value in it, which is the whole
	// point of the curve. A curve that asymptotes above zero is a discount, not a
	// diminishing return.
	assert.Zero(t, award.MultiplierPerTier[len(award.MultiplierPerTier)-1],
		"the last tier must be zero; a field that is done has no more value in it")
}

// TestOneCuratorCannotWalkTheCurveByCompletingTwice
//
// THE EXPLOIT THIS EXISTS TO CLOSE. completions counts PEOPLE, not completions, and the
// guard is in the ON CONFLICT clause rather than in Go so it is atomic with the increment.
// Without it, one person re-supplies a field -- from a second account, or after an edit is
// reverted -- and drives the payout to zero, which is the exact inversion of the feature:
// the archive's most-adopted performer would become worthless to work on.
func TestOneCuratorCannotWalkTheCurveByCompletingTwice(t *testing.T) {
	ctx := context.Background()
	entity := newEntity(t)
	tiers := award.NewTiers(q())
	target := ref(entity, "performer.height")
	curator := newCurator(t)

	_, err := tiers.Record(ctx, target, curator)
	require.NoError(t, err)
	after1, err := tiers.Next(ctx, target)
	require.NoError(t, err)

	// The same curator, again and again. Each is a NO-OP rather than an error, and the
	// no-op is the correct outcome: the work was done, the field is simply already paid
	// down. A system that errored here would look broken to a curator who did real work.
	for range 4 {
		outcome, err := tiers.Record(ctx, target, curator)
		require.NoError(t, err, "a repeat completion is a no-op, not a fault")
		assert.False(t, outcome.Advanced, "and the count must not move")
	}

	after5, err := tiers.Next(ctx, target)
	require.NoError(t, err)
	assert.Equal(t, after1.Tier, after5.Tier,
		"one curator completing the same field repeatedly must not advance the tier")
	assert.Equal(t, after1.Multiplier, after5.Multiplier, "and so must not change the multiplier")
}

// TestAFieldThatIsDonePaysNothingFurther
//
// The zero tier, asserted as behaviour rather than as a property of the slice: a curator
// claiming the sixth completion of one field is told the bounty is worth zero, which is a
// statement about the FIELD and not about their work.
func TestAFieldThatIsDonePaysNothingFurther(t *testing.T) {
	ctx := context.Background()
	entity := newEntity(t)
	tiers := award.NewTiers(q())
	target := ref(entity, "performer.ethnicity")

	// Four distinct curators, so the field reaches the zero tier.
	for range 4 {
		_, err := tiers.Record(ctx, target, newCurator(t))
		require.NoError(t, err)
	}

	done, err := tiers.Next(ctx, target)
	require.NoError(t, err)
	assert.Zero(t, done.Multiplier, "a field that is done has no more value in it")
	assert.Zero(t, award.PayoutFor(20, done.Multiplier))

	// A fifth and sixth curator still get an ANSWER rather than an error, and the answer
	// does not go negative.
	for range 2 {
		_, err := tiers.Record(ctx, target, newCurator(t))
		require.NoError(t, err)
	}
	over, err := tiers.Next(ctx, target)
	require.NoError(t, err)
	assert.Zero(t, over.Multiplier, "past the end of the curve the answer is still zero, not negative")
}

// TestReadingThePriceDoesNotAdvanceIt
//
// Next() is a READ. A curator deciding whether to claim a quest needs to know what it pays,
// and if asking that question advanced the curve, every look at the price would make the
// next payout smaller -- so the archive would punish curiosity.
func TestReadingThePriceDoesNotAdvanceIt(t *testing.T) {
	ctx := context.Background()
	entity := newEntity(t)
	tiers := award.NewTiers(q())
	target := ref(entity, "performer.career")

	before, err := tiers.Next(ctx, target)
	require.NoError(t, err)
	for range 3 {
		after, err := tiers.Next(ctx, target)
		require.NoError(t, err)
		assert.Equal(t, before.Tier, after.Tier, "reading the price must not advance the curve")
		assert.Equal(t, before.Multiplier, after.Multiplier)
	}
}

// TestAPayoutIsNeverZeroForWorkThatWasDone
//
// The complement of the zero tier, and the reason the floor exists. A curator filling the
// fourth field of a well-covered entity still did the work, and a 10%-of-20 payout that
// truncated to 0 would read as "you earned nothing" -- a statement about the curator rather
// than about the field.
func TestAPayoutIsNeverZeroForWorkThatWasDone(t *testing.T) {
	// 10% of 20 is 2, so this is the un-floored case and it must be exact.
	assert.Equal(t, 2, award.PayoutFor(20, 0.1), "10% of 20 is 2")
	// The floor is for a base too small for the multiplier to leave anything: 30% of 1
	// truncates to 0, and a curator who did the work must not be told they earned nothing.
	assert.Equal(t, 1, award.PayoutFor(1, 0.3), "and the floor holds for a tiny base")
	assert.Zero(t, award.PayoutFor(20, 0), "a zero multiplier is the field being done, not a floor")
}

// TestTheSuggestedPriceFallsAsAFieldFills
//
// §7.24.3's actual claim: the formula computes a SUGGESTED price, and the author may
// override it. The suggestion has to respond to the field's state or it is not assistance,
// it is decoration.
func TestTheSuggestedPriceFallsAsAFieldFills(t *testing.T) {
	first, err := award.SuggestedPrice("performer", "performer.birthdate", 5, 0)
	require.NoError(t, err)
	later, err := award.SuggestedPrice("performer", "performer.birthdate", 5, 3)
	require.NoError(t, err)
	assert.Greater(t, first, later, "a well-covered field must be worth less to author a bounty on")

	// A bigger quest is worth more at the same tier, which is the other half.
	bigger, err := award.SuggestedPrice("performer", "performer.birthdate", 10, 0)
	require.NoError(t, err)
	assert.Greater(t, bigger, first)

	// A non-positive target is refused rather than priced at zero: "how much is it worth
	// to ask for nothing" is not a question with an answer.
	_, err = award.SuggestedPrice("performer", "performer.birthdate", 0, 0)
	require.Error(t, err)
}

// TestPointsPerQuestCompletionMatchesTheTrustEnum
//
// The mirrored constant, pinned. internal/service/authored does the same for its own copy,
// and the reason is the same: a trust weight that moves without this one moving would
// silently reprice every quest in the instance.
func TestPointsPerQuestCompletionMatchesTheTrustEnum(t *testing.T) {
	assert.Equal(t, trust.PointsPerKind[trust.KindQuestCompleted], award.PointsPerQuestCompleted,
		"award's mirror of PointsPerKind[KindQuestCompleted] has drifted")
}

// TestAPricingAuditRowRecordsBothPricesAndAnAuthor is gate 7's positive case.
func TestAPricingAuditRowRecordsBothPricesAndAnAuthor(t *testing.T) {
	ctx := context.Background()
	author := newCurator(t)

	questID := uuid.Must(uuid.NewV7())
	_, err := q().CreateAuthoredQuest(ctx, queries.CreateAuthoredQuestParams{
		ID:           questID,
		EntityType:   "performer",
		Field:        "performer.birthdate",
		Target:       5,
		BountyPoints: 100,
		AuthoredBy:   uuid.NullUUID{UUID: author, Valid: true},
	})
	require.NoError(t, err)

	// The author OVERRIDES the suggestion downward, which is the feature: the formula is
	// assistance for an authoring surface, not a pricing authority.
	row, err := q().CreateBountyPricingAudit(ctx, queries.CreateBountyPricingAuditParams{
		ID:             uuid.Must(uuid.NewV7()),
		QuestID:        questID,
		SuggestedPrice: 250,
		FinalPrice:     100,
		AuthoredBy:     author,
	})
	require.NoError(t, err)
	assert.EqualValues(t, 250, row.SuggestedPrice)
	assert.EqualValues(t, 100, row.FinalPrice,
		"the override is what was offered, and it is what the curator was shown")

	read, err := q().GetBountyPricingAudit(ctx, questID)
	require.NoError(t, err)
	assert.EqualValues(t, 250, read.SuggestedPrice,
		"the suggestion is STORED, not recomputed -- otherwise an override is indistinguishable from a stale formula")
}

// TestAPricingAuditRowWithoutAnAuthorIsRefusedByTheSchema is gate 7's firewall.
//
// Written as a raw INSERT rather than through the service, because the point is that the
// SCHEMA refuses it: a service-level check can be bypassed by any other writer, and a
// bounty with no promisor is the thing §7.24.3's re-route exists to prevent.
func TestAPricingAuditRowWithoutAnAuthorIsRefusedByTheSchema(t *testing.T) {
	ctx := context.Background()
	author := newCurator(t)
	questID := uuid.Must(uuid.NewV7())
	_, err := q().CreateAuthoredQuest(ctx, queries.CreateAuthoredQuestParams{
		ID: questID, EntityType: "performer", Field: "performer.height", Target: 5,
		BountyPoints: 50, AuthoredBy: uuid.NullUUID{UUID: author, Valid: true},
	})
	require.NoError(t, err)

	_, err = testutil.DB().Exec(ctx, `
		INSERT INTO bounty_pricing_audit (id, quest_id, suggested_price, final_price)
		VALUES ($1, $2, 100, 100)`, uuid.Must(uuid.NewV7()), questID)
	require.Error(t, err, "a bounty with no promisor must be refused")
	assert.Contains(t, err.Error(), "authored_by",
		"the refusal must name the column, so a writer knows which promise was missing")
}

// TestASecondAuditRowForOneQuestIsRefused
//
// One audit row per bounty, because two rows for one quest means two suggested prices and
// the question "what was this quest offered at" has two answers.
func TestASecondAuditRowForOneQuestIsRefused(t *testing.T) {
	ctx := context.Background()
	author := newCurator(t)
	questID := uuid.Must(uuid.NewV7())
	_, err := q().CreateAuthoredQuest(ctx, queries.CreateAuthoredQuestParams{
		ID: questID, EntityType: "performer", Field: "performer.date", Target: 3,
		BountyPoints: 10, AuthoredBy: uuid.NullUUID{UUID: author, Valid: true},
	})
	require.NoError(t, err)

	for range 2 {
		_, err = q().CreateBountyPricingAudit(ctx, queries.CreateBountyPricingAuditParams{
			ID: uuid.Must(uuid.NewV7()), QuestID: questID,
			SuggestedPrice: 50, FinalPrice: 50, AuthoredBy: author,
		})
	}
	require.Error(t, err, "one bounty, one audit row")
}

// TestADeletedAuthorCannotSilentlyEraseAPrice
//
// ON DELETE RESTRICT, and the reason is that a promise outlives the promise-maker's account
// only if somebody can still see who made it. A SET NULL here would let the audit row
// outlive its author with nobody attached, which is a bounty with no promisor again --
// reachable by deleting a user rather than by omitting a column.
func TestADeletedAuthorCannotSilentlyEraseAPrice(t *testing.T) {
	ctx := context.Background()
	author := newCurator(t)
	questID := uuid.Must(uuid.NewV7())
	_, err := q().CreateAuthoredQuest(ctx, queries.CreateAuthoredQuestParams{
		ID: questID, EntityType: "performer", Field: "performer.tattoos", Target: 3,
		BountyPoints: 10, AuthoredBy: uuid.NullUUID{UUID: author, Valid: true},
	})
	require.NoError(t, err)
	_, err = q().CreateBountyPricingAudit(ctx, queries.CreateBountyPricingAuditParams{
		ID: uuid.Must(uuid.NewV7()), QuestID: questID,
		SuggestedPrice: 50, FinalPrice: 50, AuthoredBy: author,
	})
	require.NoError(t, err)

	_, err = testutil.DB().Exec(ctx, `DELETE FROM users WHERE id = $1`, author)
	require.Error(t, err, "deleting an author must not orphan the promise they made")
	assert.Contains(t, err.Error(), "bounty_pricing_audit",
		"the refusal must name the constraint that held")
}
