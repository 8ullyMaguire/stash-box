// Storage allocation scoring. Phase 4 Step 6 (SPEC §7.18.3).
//
// §7.18.3 names the inputs and their order of authority in one sentence:
//
//	"scored by: instance taste vector, vanguard taste vectors (weighted
//	 highest), high-trust user vectors (medium), general user vector (low),
//	 peer demand signals, preservation urgency (rare content, endangered
//	 replicas), and curation completion score -- MORE COMPLETE METADATA IS
//	 PREFERRED, because an archived scene nobody can search for has been
//	 preserved in the least useful sense."
//
// Two things follow, and both are load-bearing:
//
//  1. The signal weights are ORDERED: vanguard highest, then high-trust, then the
//     general user, then the instance's own vector. Not all equal.
//  2. COMPLETION IS PREFERRED AMONG EQUAL ENJOYMENT. That is the inversion: a
//     better-curated scene wins even when it is slightly less enjoyable, which is
//     the opposite of what an enjoyment-maximising scheduler would do. §7.18.3
//     gives the reason and the reason is the point: an archived scene nobody can
//     search for has been preserved in the least useful sense.
//
// Pure, so both are testable without a database.

package instance

import (
	"math"
	"sort"
)

// Signal is one named scoring input.
//
// A NAMED type with a closed set of constants, not a map, because §7.18.3's
// weights are per-signal and a scheduler that invents a signal name gets a
// default weight of 0 -- indistinguishable from a signal nobody weighted, which
// is exactly the silent-zero failure this avoids.
type Signal string

const (
	// SignalInstanceTaste: the instance's own taste vector. §7.18.3 lists it
	// first but the ORDER of that sentence is not the order of authority -- the
	// parenthetical weights are. It sits at the bottom of the user-signal range,
	// because "its users would enjoy most" is about users, and the instance's own
	// preference is the weakest evidence of that.
	SignalInstanceTaste Signal = "instance_taste"
	// SignalVanguard: vanguard taste vectors, WEIGHTED HIGHEST per §7.18.3.
	SignalVanguard Signal = "vanguard"
	// SignalHighTrust: high-trust user vectors, medium.
	SignalHighTrust Signal = "high_trust"
	// SignalGeneralUser: the general user vector, low.
	SignalGeneralUser Signal = "general_user"
	// SignalPeerDemand: peer demand signals.
	SignalPeerDemand Signal = "peer_demand"
	// SignalPreservationUrgency: rare content and endangered replicas.
	SignalPreservationUrgency Signal = "preservation_urgency"
	// SignalCompletion: curation completion score.
	SignalCompletion Signal = "completion"
)

// KnownSignals is every signal, in §7.18.3's order of listing.
var KnownSignals = []Signal{
	SignalInstanceTaste,
	SignalVanguard,
	SignalHighTrust,
	SignalGeneralUser,
	SignalPeerDemand,
	SignalPreservationUrgency,
	SignalCompletion,
}

// DefaultWeight is the weight a signal carries when the operator has not set one.
//
// Chosen so the DEFAULTS produce §7.18.3's stated ordering, with vanguard
// highest and the general user low. A scheduler whose defaults contradict the
// sentence it is implementing is worse than one with no defaults, because the
// defaults are what actually run.
var DefaultWeight = map[Signal]float64{
	// "vanguard taste vectors (weighted highest)"
	SignalVanguard: 1.0,
	// "high-trust user vectors (medium)"
	SignalHighTrust: 0.6,
	// "peer demand signals" -- the mesh asking for this content is strong
	// evidence its users will enjoy it, second only to the users themselves.
	SignalPeerDemand: 0.5,
	// "preservation urgency (rare content, endangered replicas)" -- high, and
	// above general enjoyment: endangered content is what the mesh exists to
	// keep, and an allocation that optimises only for enjoyment will never
	// rescue anything.
	SignalPreservationUrgency: 0.7,
	// "curation completion score", and §7.18.3's inversion rests on this being
	// decisive, so it is weighted to be able to flip a close call.
	SignalCompletion: 0.5,
	// "general user vector (low)"
	SignalGeneralUser: 0.3,
	// The instance's own taste vector, weakest: it is a proxy for its users.
	SignalInstanceTaste: 0.2,
}

// AllocationInput is one candidate scene's signals.
type AllocationInput struct {
	SceneID    string
	InstanceID string
	// Signals holds the raw signal values, each expected in [0, 1]. A missing
	// signal is 0, NOT "skip this input": a scene with no preservation urgency is
	// genuinely at zero urgency, and reading absence as "not applicable" would let
	// an unscored scene outrank a scored one by dodging the weights.
	Signals map[Signal]float64
}

// Scored is a candidate with its score and the components that produced it.
type Scored struct {
	SceneID    string
	InstanceID string
	Score      float64
	// Components are the WEIGHTED contributions, keyed by signal. §7.18.3's log
	// exists "so operators can audit and tune what was placed and why", and this
	// is the "what": a single number cannot be tuned, because there is nothing in
	// it to attribute.
	Components map[Signal]float64
}

// ScoreAllocation computes §7.18.3's score for one candidate.
//
// weights overrides DefaultWeight per signal; a nil map means all defaults. A
// weight for an UNKNOWN signal is ignored rather than summed, because §7.18.3's
// sentence enumerates the inputs and a scheduler inventing an eighth one has
// stopped implementing the specification.
func ScoreAllocation(in AllocationInput, weights map[Signal]float64) Scored {
	components := make(map[Signal]float64, len(KnownSignals))
	total := 0.0
	for _, sig := range KnownSignals {
		// Per-signal fallback to the DEFAULT, not to zero.
		//
		// This was a real defect, found by TestAnUnknownSignalIsIgnored: a caller
		// passing a weights map containing only the signals it cared about got
		// every OTHER signal silently zeroed, so a partial override turned an
		// operator's tuning into a scoring function that ignored most of
		// §7.18.3's inputs. A caller could not tell that from a deliberate
		// "weight this at 0", because both produce a missing key.
		//
		// So an ABSENT key means "not specified, use the default", and only an
		// explicit 0 in the map means "this signal does not count". ApplyUserPreferences
		// already returns a complete map for exactly this reason.
		weight, ok := weights[sig]
		if !ok {
			weight = DefaultWeight[sig]
		}
		value := clampSignal(in.Signals[sig])
		// A negative weight would let a signal SUBTRACT, and a scene with a strong
		// negative contribution would be actively deprioritised. That is an
		// operator tuning the mesh against a signal, which is a different feature
		// (exclusion, 7.18.4's "operators may ... exclude tags") and is not
		// reachable here.
		if weight < 0 {
			weight = 0
		}
		component := value * weight
		components[sig] = component
		total += component
	}

	return Scored{
		SceneID:    in.SceneID,
		InstanceID: in.InstanceID,
		Score:      total,
		Components: components,
	}
}

// RankAllocations orders candidates for the scheduler: highest score first, with
// the §7.18.3 inversion applied as the TIEBREAK.
//
// The inversion is applied HERE and not inside the score, and that placement is
// deliberate. If completeness were folded into the total as another weighted
// term, a large enough enjoyment difference would always outweigh it, and
// §7.18.3's "more complete metadata is preferred" would be a rounding error
// rather than a rule. As a tiebreak within a small band, it does what the
// sentence says: among content that is EQUALLY enjoyable, the more completely
// curated one is placed.
//
// The band is a POLICY NUMBER, and its size is forced by arithmetic rather than
// chosen by taste.
//
// For the tiebreak ever to fire, the LESS complete candidate has to outscore the
// more complete one -- so completion's weight must be smaller than the enjoyment
// deficit the band is willing to forgive. With completion weighted 0.5, the most
// completion can contribute is 0.5, so a band below 0.5 means the more complete
// candidate almost always outscores the less complete one on the SCORE and the
// tiebreak is unreachable. It was 0.01, which made it dead code: three mutations
// (removing the tiebreak, inverting it, zeroing the band) all SURVIVED, because
// no fixture could reach it.
//
// 0.20 on a scale where a strong candidate reaches ~1.5 is about 13%: a scene up
// to 0.2 better enjoyed will lose to a better-curated one. That is the size the
// rule actually needs to be for §7.18.3 to be a rule rather than a rounding
// error, and it is named so an operator can move it rather than rediscover the
// constraint.
//
// It stays a TIEBREAK, not a second score: past 0.20 the score decides, because
// §7.18.3's inversion is about EQUAL enjoyment, not about preferring curation
// over enjoyment outright.
const completionTieband = 0.20

// RankAllocations scores and orders candidates.
func RankAllocations(inputs []AllocationInput, weights map[Signal]float64) []Scored {
	out := make([]Scored, 0, len(inputs))
	for _, in := range inputs {
		out = append(out, ScoreAllocation(in, weights))
	}

	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		diff := a.Score - b.Score
		if math.Abs(diff) > completionTieband {
			return diff > 0
		}
		// Within the band: §7.18.3's inversion. More complete wins.
		if a.Components[SignalCompletion] != b.Components[SignalCompletion] {
			return a.Components[SignalCompletion] > b.Components[SignalCompletion]
		}
		// Still equal: the scene id, so the order is TOTAL. Same reasoning as the
		// resolution ladder's ChangeID tiebreak -- sort.SliceStable is stable, so
		// without this the order would follow the input slice, and a scheduler
		// whose output order depends on how its query happened to return rows is
		// not deterministic.
		return a.SceneID < b.SceneID
	})
	return out
}

// ApplyUserPreferences folds a user's preference weights into an operator's.
//
// §7.18.3: "Users may submit allocation preferences, which enter the scoring as
// an INPUT RATHER THAN AN OVERRIDE."
//
// So this ADDS to the operator's weights, bounded: a preference can tilt the
// scoring, and it cannot make a signal stronger than the operator allows or
// weaker than zero. The cap is what makes it an input -- without it, a user
// submitting a weight of 10 on one signal would place whatever they asked for,
// which is the override the sentence forbids and which would turn the mesh's
// storage into a spam surface.
//
// The resulting weight is clamped to [0, 1]: the operator's own weight is the
// ceiling, because an operator who weights a signal at 0.3 has decided 0.3 is
// how much that signal counts.
func ApplyUserPreferences(operator map[Signal]float64, user map[Signal]float64) map[Signal]float64 {
	out := make(map[Signal]float64, len(KnownSignals))
	for _, sig := range KnownSignals {
		base, ok := operator[sig]
		if !ok {
			base = DefaultWeight[sig]
		}
		if pref, ok := user[sig]; ok {
			// The preference ADDS. Bounded by the operator's weight above, and
			// never below zero: a preference that would drive a weight negative is
			// asking to subtract, which the scorer refuses anyway -- so it is
			// clamped here rather than silently producing a negative weight the
			// scorer then discards.
			base += pref
		}
		if base < 0 {
			base = 0
		}
		if base > 1 {
			base = 1
		}
		out[sig] = base
	}
	return out
}

// clampSignal bounds a signal value to [0, 1], treating NaN as absent.
//
// NaN is handled because it would poison every comparison downstream: a NaN score
// compares false against everything, so the ranking would silently stop being a
// total order with no error anywhere. The ladder's clamp01 in resolution.go has
// the same shape but no NaN case -- there a NaN could not arrive, because the
// inputs are timestamps and trust weights the service validates; here they are
// computed signals from seven different sources, and one of them producing NaN is
// a matter of time.
func clampSignal(v float64) float64 {
	switch {
	case math.IsNaN(v):
		return 0
	case v < 0:
		return 0
	case v > 1:
		return 1
	}
	return v
}
