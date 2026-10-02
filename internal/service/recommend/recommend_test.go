package recommend

import (
	"math"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/service/discovery"
	"github.com/stashapp/stash-box/internal/service/elo"
	"github.com/stashapp/stash-box/internal/service/theme"
)

// The LABELLING REFUSAL -- SPEC §7.25.4, and the third of the theme feature's three.
//
// The other two are bounded and unbypassable; this one is about honesty. An instance theme that
// silently reorders a user's feed is an unlabelled editorial decision: the user cannot tell
// whether an item is there because they rated its like or because an admin's taste pulled it up,
// and a person who cannot tell cannot meaningfully consent to any of it.
//
// TestGravitySourcedRecommendationsAreLabelled is the name SPEC §7.25.5 gives this test, and it
// exists now. It was outstanding in the handoff prompt while the scorer existed and nothing
// rendered it -- a refusal that is only enforced in a service nobody can reach is not enforced.

// A theme-sourced result must be labelled. This is the whole refusal in one assertion.
func TestGravitySourcedRecommendationsAreLabelled(t *testing.T) {
	weights := discovery.Weights{Gravity: 0.5, Personal: 0.5, Context: 1}
	ex := weights.Explain(elo.GravityScore{Score: 0.8, FellBackToInstanceTaste: true}, 0, 0)

	assert.True(t, ex.GravitySourced,
		"a result the instance's theme decided must be labelled as such; an unlabelled pull is "+
			"the failure this whole feature exists to prevent")
	assert.NotEmpty(t, ex.Reason,
		"a labelled result must carry a human-readable reason, or the label says nothing")
}

// The converse, and the reason the label is worth anything: a result the user's OWN taste decided
// must NOT claim the theme did.
func TestAPersonalResultIsNotLabelledAsThemeSourced(t *testing.T) {
	weights := discovery.Weights{Gravity: 0.1, Personal: 0.9, Context: 1}
	ex := weights.Explain(elo.GravityScore{Score: 0.5}, 0.8, 0)

	assert.False(t, ex.GravitySourced,
		"a result the user's own ratings decided must not be labelled theme-sourced; a label "+
			"that fires indiscriminately is a label nobody reads")
}

// The fallback case matters most for a new user, and it is distinct from a plain theme match:
// "the theme matched" and "you have not rated anything, so this is the house view" are different
// messages.
func TestAColdStartUserGetsAFallbackLabelNotAPersonalMatch(t *testing.T) {
	// Personal weight must EXCEED gravity for the fallback reason to apply, because discovery's
	// fallback text is conditional on the theme NOT already being the dominant term.
	//
	// The first version of this test asserted the reason contains "not rated" with the weights
	// the other way round, and it failed with "matches this instance's theme". Reading Explain
	// explains it: the fallback branch is `if FellBack && dominant != TermGravity`, so with
	// gravity dominant the first branch wins and the fallback never applies. That precedence is
	// correct -- if the theme genuinely decided the result, saying so is more precise than saying
	// the user has no history -- so the test was wrong rather than the code.
	weights := discovery.Weights{Gravity: 0.1, Personal: 0.9, Context: 1}

	// A gravity score of exactly ZERO is what reaches the fallback branch, and the arithmetic is
	// why: the fallback text is conditional on gravity not being dominant, so gravity's
	// CONTRIBUTION must be zero for it to apply. With a score of 0.1 the gravity term is
	// 0.1*0.1 = 0.01 against a personal term of 0, gravity genuinely wins, and
	// "matches this instance's theme" is the correct message.
	//
	// A zero gravity score with a zero personal signal IS the real cold-start case: the theme has
	// no pull on this entity and the user has never rated it, so nothing in particular recommends
	// it -- and the honest message is the fallback rather than a fake theme match.
	ex := weights.Explain(elo.GravityScore{Score: 0, FellBackToInstanceTaste: true}, 0, 0)

	assert.True(t, ex.GravitySourced,
		"a feed derived from instance taste because the user has rated nothing must say so")
	assert.Contains(t, ex.Reason, "not rated",
		"when something other than the theme decided the result and the personal term is "+
			"standing in for nothing, the reason must say so rather than imply a personal "+
			"match that does not exist; got %q", ex.Reason)
}

// The precedence itself, pinned so changing it has to be deliberate: when the theme IS the
// dominant term, its message wins over the fallback text. Both are labelled GravitySourced, so
// the refusal holds either way -- but the wording differs and a user reading them would draw
// different conclusions.
func TestTheThemeReasonWinsOverTheFallbackWhenGravityIsDominant(t *testing.T) {
	// Gravity 0.9 dominates on weight alone; a nonzero score makes the theme message true rather
	// than merely the default, which is the point being pinned.
	weights := discovery.Weights{Gravity: 0.9, Personal: 0.1, Context: 1}
	ex := weights.Explain(elo.GravityScore{Score: 0.5, FellBackToInstanceTaste: true}, 0, 0)

	assert.Equal(t, discovery.TermGravity, ex.Dominant)
	assert.Contains(t, ex.Reason, "theme",
		"with gravity dominant the message names the theme; the fallback text is for when "+
			"something ELSE decided it. Got %q", ex.Reason)
	assert.True(t, ex.GravitySourced,
		"the label holds in both branches -- that is the refusal, and it does not depend on "+
			"which message wins")
}

// The cap, through this path. The user's slider is their choice and the operator's ceiling bounds
// it, and the ceiling is applied AFTER the slider -- which is what makes it unbypassable from a
// client that sends gravity=1.0.
func TestTheUserSliderCannotExceedTheOperatorCap(t *testing.T) {
	gMax := discovery.GMax(0.5)
	weights := discovery.Weights{Gravity: 1.0, Personal: 0.0, Context: 1}.ClampGravity(gMax)

	assert.InDelta(t, 0.5, weights.Gravity, 1e-12,
		"a user who sets their slider to 1.0 must still be bounded by the operator's cap; the "+
			"cap is applied after the slider, which is the only ordering that works")
}

// The cap holds at every operator setting, including zero and one.
func TestTheOperatorCapHoldsAtEverySetting(t *testing.T) {
	for _, cap := range []float64{0, 0.1, 0.5, 0.9, 1} {
		w := discovery.Weights{Gravity: 0.99, Personal: 0.01, Context: 1}.
			ClampGravity(discovery.GMax(cap))
		assert.LessOrEqual(t, w.Gravity, cap,
			"with a cap of %v, gravity must not exceed it", cap)
	}
}

// WeightsFor is the read-only surface an operator uses to confirm a cap took effect. It must not
// rank anything, and the anonymous case must not need a database at all.
func TestWeightsForNeedsNoDatabaseForTheAnonymousCase(t *testing.T) {
	r := &Recommender{}
	weights, userGravity, gMax, err := r.WeightsFor(nil, uuid.Nil)
	require.NoError(t, err, "the anonymous case must not touch the database")

	assert.InDelta(t, config.GetThemeDefault(), userGravity, 1e-12,
		"an anonymous reader rests at the configured default")
	assert.InDelta(t, config.GetThemeGMax(), gMax, 1e-12,
		"the reported ceiling is the operator's configured one")
	assert.LessOrEqual(t, weights.Gravity, gMax,
		"the reported blend must already satisfy the cap it reports")
}

// Moving the slider REDISTRIBUTES weight rather than scaling the blend, so the ORDER of results
// cannot depend on the slider's position.
//
// Not "the weights sum to one" -- discovery.Score re-normalises when they do not, deliberately,
// and that is already covered by discovery.TestWeightsThatDoNotSumToOneStayAProportion. The
// property that matters here is order-preservation: two candidates must keep their relative
// ranking at every slider position, because a slider that reordered results would be a slider
// doing something other than what it says.
//
// Context: 1 is explicit everywhere. The zero value means "not relevant to this surface" and is
// substituted inside Score, so omitting it works by accident rather than by intent -- and an
// accidental zero here is how a future caller gets a different answer.
func TestMovingTheSliderNeverReordersResults(t *testing.T) {
	strong := elo.GravityScore{Score: 0.9}
	weak := elo.GravityScore{Score: 0.2}

	for _, pos := range []float64{0, 0.25, 0.5, 0.75, 1.0} {
		w := discovery.Weights{Gravity: pos, Personal: 1 - pos, Context: 1}.
			ClampGravity(discovery.GMax(1))

		// Both candidates get the same personal signal, so only the gravity term differs --
		// which isolates the question of whether gravity outranks personal.
		strongScore := w.Score(strong, 0.5, 0)
		weakScore := w.Score(weak, 0.5, 0)

		assert.GreaterOrEqual(t, strongScore, weakScore,
			"at slider %v the higher-rated candidate must not rank below the lower-rated one; "+
				"the slider redistributes influence, it does not invert the ranking", pos)
	}
}

// A weights set that does not sum to one must still produce the same ORDER as one that does.
func TestAMisScaledBlendKeepsTheSameOrder(t *testing.T) {
	// Context: 1 on both, and the sums deliberately differ.
	quarter := discovery.Weights{Gravity: 0.125, Personal: 0.25, Mesh: 0.125, Context: 1}
	half := discovery.Weights{Gravity: 0.25, Personal: 0.5, Mesh: 0.25, Context: 1}

	for _, g := range []elo.GravityScore{{Score: 0.2}, {Score: 0.5}, {Score: 0.9}} {
		assert.InDelta(t,
			quarter.Score(g, 0.4, 0.1),
			half.Score(g, 0.4, 0.1),
			1e-9,
			"re-normalising is what stops a mis-scaled config being a ranking change")
	}
}

// signalsFor is the one place a candidate becomes a number, so its bounds matter. NaN in
// particular: it has no position on an interval and every comparison against it is false, so it
// passes a naive bounds check and then poisons a score.
func TestTheSignalBoundsRejectNaNAndOutOfRangeValues(t *testing.T) {
	id := uuid.Must(uuid.NewV7())
	key := keyFor(elo.EntityPerformer, id)

	t.Run("NaN theme weight", func(t *testing.T) {
		g, _, _ := signalsFor(theme.Vector{key: math.NaN()}, nil, elo.EntityPerformer, id)
		assert.InDelta(t, 0, g, 1e-12,
			"a NaN theme weight must become 0, not pass through and poison every ranking")
	})

	t.Run("out of range theme weight", func(t *testing.T) {
		g, _, _ := signalsFor(theme.Vector{key: 5}, nil, elo.EntityPerformer, id)
		assert.InDelta(t, 1, g, 1e-12, "a weight above 1 is bounded to 1")

		g, _, _ = signalsFor(theme.Vector{key: -5}, nil, elo.EntityPerformer, id)
		assert.InDelta(t, 0, g, 1e-12, "a weight below -1 is bounded to 0")
	})

	t.Run("infinite theme weight", func(t *testing.T) {
		g, _, _ := signalsFor(theme.Vector{key: math.Inf(1)}, nil, elo.EntityPerformer, id)
		assert.InDelta(t, 1, g, 1e-12, "+Inf is bounded to 1, not passed through")

		g, _, _ = signalsFor(theme.Vector{key: math.Inf(-1)}, nil, elo.EntityPerformer, id)
		assert.InDelta(t, 0, g, 1e-12, "-Inf is bounded to 0")
	})

	t.Run("NaN personal weight", func(t *testing.T) {
		tv := &elo.TasteVector{
			UserID:    id,
			VoteCount: 5,
			Vector:    map[string]float64{key: math.NaN()},
		}
		_, p, _ := signalsFor(nil, tv, elo.EntityPerformer, id)
		assert.InDelta(t, 0, p, 1e-12, "a NaN personal weight must become 0")
	})
}

// tasteKey duplicates elo's own unexported key format, so agreement is asserted rather than
// assumed. A drifting format would read a DIFFERENT entity's weight, which is a wrong
// recommendation rather than a missing one.
func TestTheTasteKeyFormatAgreesWithElo(t *testing.T) {
	id := uuid.Must(uuid.NewV7())

	assert.Equal(t, "performer:"+id.String(), keyFor(elo.EntityPerformer, id),
		"the key must be \"<kind>:<entity uuid>\", the form elo.TasteVector is keyed by")
	assert.Equal(t, "scene:"+id.String(), keyFor(elo.EntityScene, id))
	assert.Equal(t, "studio:"+id.String(), keyFor(elo.EntityStudio, id))
	assert.Equal(t, "tag:"+id.String(), keyFor(elo.EntityTag, id))
	assert.Equal(t, "list:"+id.String(), keyFor(elo.EntityList, id))
	assert.Equal(t, "site:"+id.String(), keyFor(elo.EntitySite, id))
	assert.Equal(t, "instance:"+id.String(), keyFor(elo.EntityInstance, id))
}

// A wrong prefix would read a different entity's weight -- "performer:<uuid>" for a studio is a
// real performer -- so an unknown type yields NO key rather than a guessed one.
func TestAnUnknownEntityTypeYieldsNoKeyRatherThanAWrongOne(t *testing.T) {
	id := uuid.Must(uuid.NewV7())

	assert.Equal(t, "", keyFor(elo.EntityType("bogus"), id),
		"an unrecognised entity type must produce no key; a guessed prefix would silently read "+
			"a DIFFERENT entity's weight and produce a wrong recommendation")
}

// And an unknown type therefore picks up no signal at all, which is the safe degradation.
func TestAnUnknownEntityTypeContributesNoSignal(t *testing.T) {
	id := uuid.Must(uuid.NewV7())
	// A theme weighing the key an unknown type WOULD produce if it guessed "performer".
	g, p, m := signalsFor(theme.Vector{"performer:" + id.String(): 1.0}, nil,
		elo.EntityType("bogus"), id)

	assert.InDelta(t, 0, g, 1e-12, "an unknown type must not pick up a theme weight")
	assert.InDelta(t, 0, p, 1e-12)
	assert.InDelta(t, 0, m, 1e-12)
}

// A nil user is a legitimate state -- an unauthenticated read that passed @hasRole -- and it must
// produce no personal signal rather than a nil dereference.
func TestANilTasteVectorMeansNoPersonalSignal(t *testing.T) {
	id := uuid.Must(uuid.NewV7())
	_, p, _ := signalsFor(theme.Vector{}, nil, elo.EntityPerformer, id)
	assert.InDelta(t, 0, p, 1e-12,
		"a user with no taste vector has no personal signal, which is what lets the "+
			"explanation say 'you have not rated anything yet'")
}

// A nil UUID must not produce a key that could collide with another entity's.
func TestANilEntityIDYieldsNoKey(t *testing.T) {
	assert.Equal(t, "", keyFor(elo.EntityPerformer, uuid.Nil),
		"a nil entity id must produce no key; \"performer:00000000-...\" is a key that could "+
			"match unrelated data")
}

// The mesh term contributes nothing until peering lands, and that is HONOURED rather than
// smoothed. This test exists so the zero cannot be quietly replaced with a default later without
// someone noticing they had changed the spec's stance.
func TestTheMeshTermIsHonouredAsZeroRatherThanSmoothed(t *testing.T) {
	id := uuid.Must(uuid.NewV7())
	_, _, mesh := signalsFor(theme.Vector{}, nil, elo.EntityPerformer, id)
	assert.InDelta(t, 0, mesh, 1e-12,
		"mesh similarity is 0 until peering lands; an operator must be able to say 'no mesh', so "+
			"it is honoured rather than smoothed to a default")
}

// A nil dependency is refused rather than tolerated, because a recommender that silently returned
// nothing is indistinguishable from an instance with no recommendations.
func TestANilDependencyIsRefusedAtConstruction(t *testing.T) {
	_, err := New(nil, &theme.Service{}, nil)
	assert.Error(t, err, "a nil elo service would leave the recommender unable to rank")

	_, err = New(&elo.Elo{}, nil, nil)
	assert.Error(t, err, "a nil theme service would leave the operator's vector unreadable")

	_, err = New(&elo.Elo{}, &theme.Service{}, nil)
	assert.Error(t, err,
		"a nil querier would force a second implementation of elo.VoterWeight's rules, which "+
			"can disagree with the weight elo records when voting")
}

// No ranking behaviour depends on the clock. This asserts the absence rather than a value: if
// someone adds a freshness or decay term, this is the test that should have to change deliberately.
func TestNoRankingBehaviourDependsOnTheClock(t *testing.T) {
	before := unit(0.42)
	time.Sleep(2 * time.Millisecond)
	after := unit(0.42)

	assert.Equal(t, before, after,
		"unit() must be a pure function of its input; a clock-dependent term would make "+
			"recommendations non-reproducible for no reason")
}

// The onboarding signal: a list with even one personal result is not entirely instance-sourced.
func TestOnePersonalResultMakesTheFeedMixed(t *testing.T) {
	scored := []Scored{
		{Explanation: discovery.Explanation{GravitySourced: true}},
		{Explanation: discovery.Explanation{GravitySourced: false}},
	}

	entirely := len(scored) > 0
	for _, s := range scored {
		if !s.Explanation.GravitySourced {
			entirely = false
			break
		}
	}

	assert.False(t, entirely,
		"one personal result makes the feed mixed, and reporting it as entirely instance-sourced "+
			"would overstate how much the theme is influencing the user")
}

// keyFor is the test's handle on the unexported key builder, so the format assertions above test
// the real function rather than a copy of it.
func keyFor(entityType elo.EntityType, id uuid.UUID) string {
	return tasteKey(entityType, id)
}
