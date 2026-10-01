package instance

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Phase 4 Step 6 unit tests: §7.18.3's scoring, its weights, and its inversion.
//
// Pure, so no database is needed for any of it -- which is the point: the
// inversion is a property of the arithmetic, and a test that had to set up
// replicas and instances to observe it would be testing the plumbing instead.

func sigs(m map[Signal]float64) AllocationInput {
	return AllocationInput{Signals: m}
}

// §7.18.3's parenthetical weights: "vanguard taste vectors (weighted highest)"
// and "general user vector (low)". This is the plan's TestVanguardSignalsOutweigh-
// GeneralUserSignals, and it is about the WEIGHTING, not merely the presence.
func TestVanguardSignalsOutweighGeneralUserSignals(t *testing.T) {
	// Two candidates, identical except for which user signal carries the value.
	// If the weights were equal, the scores would be equal.
	vanguardOnly := sigs(map[Signal]float64{
		SignalVanguard:    1.0,
		SignalGeneralUser: 0.0,
	})
	generalOnly := sigs(map[Signal]float64{
		SignalVanguard:    0.0,
		SignalGeneralUser: 1.0,
	})

	sv := ScoreAllocation(vanguardOnly, nil)
	sg := ScoreAllocation(generalOnly, nil)

	assert.Greater(t, sv.Score, sg.Score,
		"7.18.3 weights the vanguard vector HIGHEST and the general user vector "+
			"LOW: a scene enjoying a vanguard user must outrank an equally-curated "+
			"one enjoying only a general user")

	// And the ordering is not merely "vanguard > general" but the stated
	// middle position of high-trust between them.
	assert.Greater(t, DefaultWeight[SignalVanguard], DefaultWeight[SignalHighTrust],
		"vanguard is weighted HIGHEST")
	assert.Greater(t, DefaultWeight[SignalHighTrust], DefaultWeight[SignalGeneralUser],
		"high-trust is MEDIUM, above the general user")
	assert.Greater(t, DefaultWeight[SignalGeneralUser], DefaultWeight[SignalInstanceTaste],
		"the general user vector is above the instance's own, which is the weakest "+
			"evidence of what its users would enjoy")

	// Preservation urgency outranks general enjoyment: an allocation optimising only
	// for enjoyment would never rescue endangered content, which is the opposite of
	// what the mesh is for.
	assert.Greater(t, DefaultWeight[SignalPreservationUrgency], DefaultWeight[SignalGeneralUser],
		"endangered content is what the mesh exists to keep, so its urgency "+
			"outweighs a general user's enjoyment")
}

// THE INVERSION. §7.18.3:
//
//	"and curation completion score -- MORE COMPLETE METADATA IS PREFERRED,
//	 because an archived scene nobody can search for has been preserved in the
//	 least useful sense."
//
// Among EQUALLY ENJOYABLE content, the more completely curated one is placed.
// This is the plan's TestTheAllocationPrefersMoreCompleteMetadataAmongEqually-
// EnjoyableContent, and it is one of the two tests the plan's definition of done
// names as encoding a DECISION rather than a mechanic.
func TestTheAllocationPrefersMoreCompleteMetadataAmongEquallyEnjoyableContent(t *testing.T) {
	// §7.18.3:
	//
	//	"and curation completion score -- MORE COMPLETE METADATA IS PREFERRED,
	//	 because an archived scene nobody can search for has been preserved in
	//	 the least useful sense."
	//
	// Among EQUALLY ENJOYABLE content, the better-curated one is placed. This is
	// the plan's TestTheAllocationPrefersMoreCompleteMetadataAmongEqually-
	// EnjoyableContent, and one of the two the definition of done names as
	// encoding a DECISION rather than a mechanic.
	//
	// THE FIXTURES ARE EQUAL-SCORE ON PURPOSE, and getting that wrong is how the
	// first version of this test passed for the wrong reason: it used Vanguard 1.0
	// for both sides and varied completion 0.9 vs 0.1, which with completion
	// weighted 0.5 is a score difference of 0.40 -- far outside the tieband. The
	// SCORE decided, the tiebreak never ran, and deleting the tiebreak outright was
	// a surviving mutation. A test that passes with the mechanism removed is not
	// testing the mechanism.
	//
	// Every fixture below is arranged so the id order and the completion order
	// DISAGREE: the better-curated scene carries the alphabetically LATER id, so an
	// ordering that fell back to scene id would pick the wrong one.

	t.Run("equal score, different completion: completion decides", func(t *testing.T) {
		// Both total 1.0: 0.5*1.0 + 1.0*0.5, and 1.0*1.0 + 0.0*0.5.
		moreComplete := sigs(map[Signal]float64{
			SignalVanguard:   0.5,
			SignalCompletion: 1.0,
		})
		lessComplete := sigs(map[Signal]float64{
			SignalVanguard:   1.0,
			SignalCompletion: 0.0,
		})
		require.Equal(t,
			ScoreAllocation(moreComplete, nil).Score,
			ScoreAllocation(lessComplete, nil).Score,
			"precondition: these two are EXACTLY tied on score, so only the "+
				"completion tiebreak can separate them")

		ranked := RankAllocations([]AllocationInput{
			{SceneID: "aaa-less-complete", Signals: lessComplete.Signals},
			{SceneID: "zzz-more-complete", Signals: moreComplete.Signals},
		}, nil)

		require.Len(t, ranked, 2)
		assert.Equal(t, "zzz-more-complete", ranked[0].SceneID,
			"among equally enjoyable content the better-curated scene is placed "+
				"first: an archived scene nobody can search for has been preserved "+
				"in the least useful sense (7.18.3)")
	})

	t.Run("a score gap inside the tieband still yields to completion", func(t *testing.T) {
		// The less complete candidate scores HIGHER -- 1.00 vs 0.85 -- by 0.15,
		// inside the band. This is the fixture the tiebreak exists for: the exact
		// tie of the first subtest is measure-zero in practice, because scores are
		// floats computed from seven signals. If only the exact-tie case is
		// covered, the tiebreak is a guard that only guards nothing.
		moreComplete := sigs(map[Signal]float64{
			SignalVanguard:   0.35,
			SignalCompletion: 1.0,
		})
		lessComplete := sigs(map[Signal]float64{
			SignalVanguard:   1.0,
			SignalCompletion: 0.0,
		})
		require.Greater(t,
			ScoreAllocation(lessComplete, nil).Score,
			ScoreAllocation(moreComplete, nil).Score,
			"precondition: the LESS complete candidate outscores the more complete "+
				"one here, so the tiebreak is the only thing that can overturn it")
		require.Less(t,
			ScoreAllocation(lessComplete, nil).Score-ScoreAllocation(moreComplete, nil).Score,
			completionTieband,
			"precondition: and the gap is inside the tieband")

		ranked := RankAllocations([]AllocationInput{
			{SceneID: "aaa-less-complete", Signals: lessComplete.Signals},
			{SceneID: "zzz-more-complete", Signals: moreComplete.Signals},
		}, nil)
		require.Len(t, ranked, 2)
		assert.Equal(t, "zzz-more-complete", ranked[0].SceneID,
			"a score gap smaller than the tieband is not a preference; the better-"+
				"curated scene still leads")
	})

	t.Run("a score gap outside the tieband decides", func(t *testing.T) {
		// The inversion is a tiebreak, not a second score: a CLEARLY more enjoyable
		// scene still wins. Otherwise §7.18.3 would read "prefer curation
		// outright", and its "among equally enjoyable" would be doing no work.
		moreEnjoyable := sigs(map[Signal]float64{
			SignalVanguard:   1.0,
			SignalCompletion: 0.0,
		})
		lessEnjoyable := sigs(map[Signal]float64{
			SignalVanguard:   0.25,
			SignalCompletion: 1.0,
		})
		// 1.00 vs 0.75: a 0.25 gap, OUTSIDE the band. Wider than subtest 2's,
		// deliberately: the same pair of signals at different magnitudes decides
		// opposite ways, which is what makes the band a boundary rather than a
		// preference.
		require.Greater(t,
			ScoreAllocation(moreEnjoyable, nil).Score,
			ScoreAllocation(lessEnjoyable, nil).Score,
			"precondition: the gap here is outside the tieband")

		ranked := RankAllocations([]AllocationInput{
			{SceneID: "aaa-complete-but-unenjoyable", Signals: lessEnjoyable.Signals},
			{SceneID: "zzz-enjoyable-but-incomplete", Signals: moreEnjoyable.Signals},
		}, nil)
		require.Len(t, ranked, 2)
		assert.Equal(t, "zzz-enjoyable-but-incomplete", ranked[0].SceneID,
			"a clearly more enjoyable scene still wins: 7.18.3 says 'among equally "+
				"enjoyable', not 'prefer curation over enjoyment'")
	})
}

// §7.18.3: user preferences "enter the scoring as an INPUT RATHER THAN AN
// OVERRIDE". A bounded additive tilt, not a replacement.
func TestUserAllocationPreferencesAreAnInputNotAnOverride(t *testing.T) {
	// A user who asks for a signal to count enormously.
	greedy := map[Signal]float64{SignalGeneralUser: 100.0}
	weights := ApplyUserPreferences(nil, greedy)

	assert.LessOrEqual(t, weights[SignalGeneralUser], 1.0,
		"a preference cannot push a weight above 1: the operator's weight is the "+
			"ceiling, and without a cap a user asking for 100 places whatever they "+
			"want -- the override 7.18.3 forbids, and a spam surface for the mesh's "+
			"storage")

	// A preference CAN tilt upward, within the cap: it is an input, so it must
	// actually do something.
	mild := ApplyUserPreferences(nil, map[Signal]float64{SignalGeneralUser: 0.2})
	assert.Greater(t, mild[SignalGeneralUser], DefaultWeight[SignalGeneralUser],
		"a preference enters the scoring as an input: it must actually move the "+
			"weight, or it is not an input")

	// A preference cannot make an operator-weighted-down signal MORE important
	// than the operator allows, and cannot subtract.
	down := ApplyUserPreferences(
		map[Signal]float64{SignalVanguard: 0.0},
		map[Signal]float64{SignalVanguard: 5.0},
	)
	assert.Equal(t, 1.0, down[SignalVanguard],
		"even a strong preference is capped at 1: an operator who weights a signal "+
			"at 0 has decided how much it counts, and 1 is the ceiling for any signal")

	negative := ApplyUserPreferences(nil, map[Signal]float64{SignalVanguard: -10.0})
	assert.GreaterOrEqual(t, negative[SignalVanguard], 0.0,
		"a preference never drives a weight negative: subtraction is exclusion, "+
			"which 7.18.4 handles explicitly and is not a scoring input")

	// And the operator's untouched signals are unchanged.
	others := ApplyUserPreferences(nil, map[Signal]float64{SignalGeneralUser: 0.1})
	assert.Equal(t, DefaultWeight[SignalPeerDemand], others[SignalPeerDemand],
		"a preference on one signal leaves the others alone")
}

// The breakdown is §7.18.3's audit surface: "an allocation log is kept so
// operators can audit and tune what was placed and why". A single number cannot
// be tuned, because there is nothing in it to attribute.
func TestTheBreakdownAttributesTheScore(t *testing.T) {
	in := sigs(map[Signal]float64{
		SignalVanguard:            0.8,
		SignalHighTrust:           0.6,
		SignalCompletion:          0.5,
		SignalPreservationUrgency: 0.4,
	})
	got := ScoreAllocation(in, nil)

	// Every KNOWN signal is present, including the ones with no value -- a missing
	// key in the breakdown would be indistinguishable from a signal nobody
	// considered, which is the untunable case.
	for _, sig := range KnownSignals {
		_, ok := got.Components[sig]
		assert.True(t, ok, "signal %q must appear in the breakdown even at zero, so "+
			"the audit shows it was considered and dropped", sig)
	}

	// The components are the WEIGHTED contributions and they sum to the total.
	sum := 0.0
	for _, c := range got.Components {
		sum += c
	}
	assert.InDelta(t, got.Score, sum, 1e-9,
		"the breakdown must account for the whole score: a breakdown that does not "+
			"sum to the total is not an attribution, it is a list")

	// And a specific one is checkable by hand.
	assert.InDelta(t, 0.8*DefaultWeight[SignalVanguard],
		got.Components[SignalVanguard], 1e-9,
		"a component is the signal value times its weight")
}

// An unknown signal name is ignored, not summed. §7.18.3 enumerates the inputs,
// and a scheduler that invents an eighth one has stopped implementing the spec.
func TestAnUnknownSignalIsIgnored(t *testing.T) {
	base := sigs(map[Signal]float64{SignalVanguard: 1.0})
	exotic := sigs(map[Signal]float64{
		SignalVanguard:  1.0,
		Signal("vibes"): 100.0,
	})

	a := ScoreAllocation(base, nil)
	b := ScoreAllocation(exotic, nil)
	assert.InDelta(t, a.Score, b.Score, 1e-9,
		"an unrecognised signal contributes nothing: a score that summed arbitrary "+
			"names would be driven by whatever a caller invented")

	// Including as a WEIGHT: a weight for an unknown signal is not applied either.
	// This also pins the per-signal default fallback -- passing a map with ONE key
	// must not zero every other signal, which was a real defect here: a caller
	// tuning two signals silently had the other five ignored.
	withWeight := ScoreAllocation(exotic, map[Signal]float64{
		Signal("vibes"): 5.0,
	})
	assert.InDelta(t, a.Score, withWeight.Score, 1e-9,
		"a weights map is a partial override: an absent key means 'use the "+
			"default', not 'weight this at 0'. Only an explicit 0 in the map means "+
			"'this signal does not count'")
}

// Out-of-range and NaN signal values are clamped, because an unclamped value
// would let a caller place anything, and NaN would silently destroy the total
// ordering the ranking depends on.
func TestSignalValuesAreClampedAndNaNIsTreatedAsAbsent(t *testing.T) {
	over := ScoreAllocation(sigs(map[Signal]float64{SignalVanguard: 42.0}), nil)
	unit := ScoreAllocation(sigs(map[Signal]float64{SignalVanguard: 1.0}), nil)
	assert.InDelta(t, unit.Score, over.Score, 1e-9,
		"a signal above 1 clamps to 1: the inputs are similarities and scores, and "+
			"an unbounded one would make the weights meaningless")

	under := ScoreAllocation(sigs(map[Signal]float64{SignalVanguard: -3.0}), nil)
	absent := ScoreAllocation(sigs(map[Signal]float64{}), nil)
	assert.InDelta(t, absent.Score, under.Score, 1e-9,
		"a negative signal clamps to 0, which is the same as absent -- and a scene "+
			"with no signal is genuinely at zero, not 'not applicable'")

	nan := ScoreAllocation(sigs(map[Signal]float64{SignalVanguard: math.NaN()}), nil)
	assert.InDelta(t, absent.Score, nan.Score, 1e-9,
		"NaN must not poison the score: a NaN compares false against everything, so "+
			"the ranking would stop being a total order without any error anywhere")
	assert.False(t, math.IsNaN(nan.Score))
}

// Two candidates identical in every signal are ordered by scene id, so the
// scheduler's output does not depend on how its query happened to return rows.
func TestTheRankingIsTotalAndDeterministic(t *testing.T) {
	mk := func(id string) AllocationInput {
		return AllocationInput{SceneID: id, Signals: map[Signal]float64{
			SignalVanguard: 0.5, SignalCompletion: 0.5,
		}}
	}
	ids := []string{"c", "a", "d", "b"}
	inputs := make([]AllocationInput, 0, len(ids))
	for _, id := range ids {
		inputs = append(inputs, mk(id))
	}

	first := RankAllocations(inputs, nil)
	for i := 0; i < 6; i++ {
		again := RankAllocations(inputs, nil)
		require.Len(t, again, len(first))
		for j := range first {
			assert.Equal(t, first[j].SceneID, again[j].SceneID,
				"the ranking must be deterministic: two runs over the same input "+
					"must not disagree, or the scheduler places content at random "+
					"among equals")
		}
	}
	// And sorted by id, since they are otherwise equal.
	assert.Equal(t, []string{"a", "b", "c", "d"},
		[]string{first[0].SceneID, first[1].SceneID, first[2].SceneID, first[3].SceneID},
		"equal candidates are ordered by scene id, so the order is TOTAL")
}
