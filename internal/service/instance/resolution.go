// Conflict resolution: the ORDER, as a pure function. Phase 4 Step 4
// (SPEC §7.18.1).
//
// §7.18.1 is unusually explicit, and the explicitness is the whole point:
//
//	"Conflicts resolve in this order, and the order is the specification:
//	 recency plus trust weight, then community vote, then steward
//	 arbitration, then fork. ... hiding it behind a last-write wins is the
//	 thing this ordering exists to prevent."
//
// So the ladder below is written as a function that RETURNS ITS OWN STAGE. Not
// a function that returns a winner, with the order implied by the shape of the
// code — the winner alone cannot express which of four passes decided it, and
// that is precisely the fact an operator needs to see. A caller gets both.
//
// The DB-backed half is change_resolution.go.

package instance

import (
	"sort"
	"strconv"
	"time"

	"github.com/gofrs/uuid"
)

// ResolutionStage is which ordered pass decided a conflict. The value IS the
// specification, and it is recorded, not inferred.
type ResolutionStage string

const (
	// StageNone means no conflict was presented.
	StageNone ResolutionStage = "none"
	// StageUnanimous means the versions agree, so no ordered pass was needed.
	// Not the same as StageRecency: "there was no disagreement" and "the
	// disagreement was settled by the first pass" are different answers, and
	// collapsing them would report a conflict resolution that never happened.
	StageUnanimous ResolutionStage = "unanimous"
	// StageRecency: recency plus trust weight settled it. The first pass.
	StageRecency ResolutionStage = "recency"
	// StageCommunityVote: the community vote settled it. The second pass.
	StageCommunityVote ResolutionStage = "community_vote"
	// StageStewardArbitration: a steward decided. The third pass.
	StageStewardArbitration ResolutionStage = "steward_arbitration"
	// StageFork: genuinely ambiguous, so both versions are kept with a
	// divergence marker. The fourth pass, and a SUCCESSFUL outcome.
	StageFork ResolutionStage = "fork"
)

// OrderedStages is the specification's order, cheapest-and-most-authoritative
// first. Exported so a test can assert the ladder's shape and so an operator
// surface can render it.
var OrderedStages = []ResolutionStage{
	StageRecency,
	StageCommunityVote,
	StageStewardArbitration,
	StageFork,
}

// Version is one candidate version of an entity, as presented to the resolver.
//
// Recency and trust are the FIRST pass, and they are two separate inputs: §7.18.1
// says "recency PLUS trust weight", not "recency weighted by trust". So both are
// fields, and a version with a high trust weight and an old timestamp is NOT
// automatically ahead of a fresh one from a newcomer.
type Version struct {
	ChangeID uuid.UUID
	// OriginatingInstance is whose version this is — §7.18.1 requires users to
	// be able to see which instances hold which version, so it is carried on the
	// candidate rather than looked up later.
	OriginatingInstance uuid.UUID
	EntityType          string
	EntityID            uuid.UUID
	// OriginatedAt is the origin timestamp. This is RECENCY OF THE CLAIM, not of
	// when this instance received it: receiving a stale change late must not make
	// it look fresh, and ordering on local receipt time is precisely the
	// last-write-wins failure the ordering exists to prevent.
	OriginatedAt time.Time
	// TrustWeight is the originating user's attestation weight at this receiver,
	// from attestation.go's EffectiveWeight. 0 for a local unranked user.
	TrustWeight float64
}

// LadderVote is one community vote AS INPUT TO THE LADDER. Named apart from the
// persisted ChangeVote for the same reason as LadderArbitration.
type LadderVote struct {
	VoterUserID uuid.UUID
	// Keep votes for the resolution that KEEPS this version; Discard votes to
	// drop it. Named from the version's point of view, so "keep" always means
	// "keep this one" regardless of which side the resolver is scoring.
	Keep bool
	// Weight is the voter's trust weight, snapshotted at cast time (see
	// TallyCommunityVotes for why it is snapshotted).
	Weight float64
}

// LadderArbitration is a steward's decision AS INPUT TO THE LADDER, the third
// pass. Named apart from the persisted steward_arbitrations row (which the
// service calls Arbitration) because the two are different things: this is what
// the resolver was handed, that is what the database recorded. Conflating them
// would let a resolver be handed a row it did not check the staleness of.
type LadderArbitration struct {
	StewardUserID uuid.UUID
	// KeepVersion decides WHICH version survives. There is deliberately no
	// "fork" outcome here: forking is what the ladder falls through TO when
	// arbitration is absent, and letting a steward also express it would make the
	// fourth pass reachable from the third and blur the order.
	KeepVersion bool
	Rationale   string
}

// Resolution is the outcome, INCLUDING which pass decided it.
type Resolution struct {
	Stage ResolutionStage
	// Winner is the change that survived, or nil for StageFork and StageUnanimous
	// (fork keeps BOTH, so there is no single winner; unanimous means every
	// version agreed, so none is distinguished).
	Winner *Version
	// Falses are the versions retained alongside the winner at StageFork. Always
	// empty at every other stage: a resolution that keeps a losing version
	// without marking it as a fork is the last-write-wins failure wearing a
	// different hat.
	Falses []Version
	// Why explains the decision in words, for the operator surface and for the
	// user-visible reason a conflict resolved the way it did. Never empty on a
	// real resolution.
	Why string
}

// Score pairs a version with its first-pass score.
type Score struct {
	Version Version
	// Recency is the origin timestamp, used for comparison.
	Recency time.Time
	Trust   float64
}

// scoreRecencyAndTrust computes the FIRST pass's score.
//
// §7.18.1 names two ingredients and no coefficients, so this is a documented
// judgement call rather than a derivation, and it is isolated in one function so
// the choice is visible and changeable in one place.
//
// The shape: trust is a MULTIPLIER on a bounded recency score, not an additive
// bonus. Additive is the tempting form and it is wrong here — an additive trust
// bonus lets a very old change from a high-trust user beat a fresh one from
// everyone else, which means a stale edit is preserved by reputation alone. A
// multiplier keeps both inputs in play: trust sets the ceiling, recency orders
// within it.
//
// recencyScore is normalised to (0,1] over the observed window, so two versions
// from instants a microsecond apart are distinguished and a version is never
// scored 0 (which would silently discard it).
func scoreRecencyAndTrust(v Version, oldest, newest time.Time) float64 {
	recency := recencyScore(v.OriginatedAt, oldest, newest)
	return recency * (0.5 + 0.5*clamp01(v.TrustWeight))
}

// recencyScore normalises a timestamp to (0,1] over [oldest, newest].
//
// Two cases get special scores, and both were found by a test that failed first:
//
//   - An ABSENT timestamp scores 0.5, neutrally. Scoring it at the floor (its
//     first implementation) treats "we do not know when this happened" as "this
//     happened long ago", so a change whose provenance date was never recorded
//     loses every conflict it appears in. A missing field is not evidence of age.
//   - A genuinely older timestamp scores the 0.01 floor rather than 0. A version
//     scoring 0 would lose every comparison, and "loses every comparison" is not
//     the same as "is older" -- it is "is erased". The floor keeps the
//     oldest-known version strictly ranked below every other while remaining a
//     real score.
func recencyScore(t, oldest, newest time.Time) float64 {
	const floor = 0.01

	// An absent timestamp scores NEUTRALLY, and this check comes FIRST.
	//
	// It has to precede the range logic below, and finding that out was the point:
	// with a single stamped candidate the range collapses to a point, the
	// `newest.Equal(oldest)` branch returned the TOP of the range for everyone,
	// and the neutral branch below it was dead code. The test caught it as a fork
	// where a recency win was correct.
	//
	// A zero time is not "before the oldest", it is ABSENT, and the two need
	// different scores: see the note on the branch at the bottom of this function.
	if t.IsZero() {
		return 0.5
	}

	if newest.Equal(oldest) {
		// A single version, or several sharing one timestamp: no recency
		// information exists, so every version gets the top of the range and the
		// tie is broken on trust alone. Returning the floor here would make one
		// arbitrary instant decide the conflict, which is last-write-wins with
		// extra steps.
		return 1.0
	}
	if t.After(newest) {
		return 1.0
	}
	if t.Before(oldest) {
		// Genuinely older than everything observed, which is NOT the same as
		// absent. A real timestamp before the range is the oldest thing we know
		// of, and it scores at the floor so it is strictly ranked below every
		// other version while still being a real score rather than an erasure.
		return floor
	}
	frac := float64(t.Sub(oldest)) / float64(newest.Sub(oldest))
	if frac <= 0 {
		return floor
	}
	if frac >= 1 {
		return 1.0
	}
	return floor + (1.0-floor)*frac
}

func clamp01(v float64) float64 {
	switch {
	case v < 0:
		return 0
	case v > 1:
		return 1
	}
	return v
}

// ResolveConflict runs the ladder in §7.18.1's order and reports which pass
// decided it.
//
// THE ORDER IS THE SPECIFICATION, and this function is where that is enforced.
// Each pass runs only if the one before it did not DECIDE. A pass may fail to
// decide -- that is what a tie is -- and then the next pass runs. What it must
// never do is be SKIPPED while an earlier pass is still capable of deciding, and
// it must never be consulted before an earlier pass has had its turn.
//
// The two mistakes this shape prevents:
//   - a later cheap pass pre-empting a dearer one (asking for a community vote
//     when recency would have settled it), and
//   - recency deciding on its own when it is not entitled to (recency settling a
//     genuine tie, which is last-write-wins — the named failure).
//
// A tie at the recency pass falls THROUGH to the community vote. It does not
// fall out of the ladder, and it is not resolved by picking one.
func ResolveConflict(versions []Version, votes []LadderVote, arbitration *LadderArbitration) Resolution {
	// Zero or one version is not a conflict. One version is not even a
	// disagreement, so it is StageUnanimous rather than "resolved by recency" —
	// see StageUnanimous.
	if len(versions) < 2 {
		return Resolution{
			Stage: StageUnanimous,
			Why:   "only one version exists, so there is nothing to resolve",
		}
	}

	// ---- PASS 1: recency plus trust weight. The first pass. ----
	oldest, newest := timeBounds(versions)
	ordered := make([]Version, len(versions))
	copy(ordered, versions)
	// Deterministic total order: score DESC, then OriginatedAt DESC, then
	// ChangeID as the final tiebreak.
	//
	// The ChangeID tiebreak is load-bearing. Without it, two versions with
	// identical timestamps and identical trust weights have NO defined order, and
	// Go's sort.Slice is not stable — so which of them "wins" would depend on
	// input order, i.e. on map iteration or a slice assembled differently. That is
	// last-write-wins with the timestamps removed: an arbitrary winner presented
	// as a recency outcome.
	sort.Slice(ordered, func(i, j int) bool {
		si := scoreRecencyAndTrust(ordered[i], oldest, newest)
		sj := scoreRecencyAndTrust(ordered[j], oldest, newest)
		if si != sj {
			return si > sj
		}
		if !ordered[i].OriginatedAt.Equal(ordered[j].OriginatedAt) {
			return ordered[i].OriginatedAt.After(ordered[j].OriginatedAt)
		}
		return ordered[i].ChangeID.String() < ordered[j].ChangeID.String()
	})

	top := ordered[0]
	runnerUp := ordered[1]
	// A DECISIVE margin, not merely "not equal". Two versions scored within this
	// margin are a tie for the purposes of pass 1, and a tie falls through to
	// the community vote rather than being handed to recency. Deciding a real tie
	// on recency is the exact failure §7.18.1 names.
	const decisiveMargin = 0.01
	if scoreRecencyAndTrust(top, oldest, newest)-
		scoreRecencyAndTrust(runnerUp, oldest, newest) > decisiveMargin {
		winner := top
		return Resolution{
			Stage:  StageRecency,
			Winner: &winner,
			Falses: nil,
			Why: "recency plus trust weight: " + top.OriginatingInstance.String() +
				" leads the ranking and the margin is decisive",
		}
	}

	// ---- PASS 2: community vote. Only reached when pass 1 could not decide. ----
	keepWeight, discardWeight := tally(votes)
	const voteMargin = 0.01
	if keepWeight-discardWeight > voteMargin ||
		discardWeight-keepWeight > voteMargin {
		decided := keepWeight > discardWeight
		// A decisive community vote decides PASS 2 even if it favours the
		// runner-up. §7.18.1's ladder is ordered by authority, not by
		// agreement: the community vote is the second pass precisely because a
		// recency tie is not something recency should break, and a community that
		// decisively prefers the other version has said so.
		chosen := top
		if !decided {
			chosen = runnerUp
		}
		winner := chosen
		return Resolution{
			Stage:  StageCommunityVote,
			Winner: &winner,
			Falses: nil,
			Why: "recency was tied, so the community vote decided: " +
				sideName(decided) + " carries weight " + formatWeight(decided, keepWeight, discardWeight),
		}
	}

	// ---- PASS 3: steward arbitration. ----
	if arbitration != nil {
		chosen := top
		if !arbitration.KeepVersion {
			chosen = runnerUp
		}
		winner := chosen
		return Resolution{
			Stage:  StageStewardArbitration,
			Winner: &winner,
			Falses: nil,
			Why: "recency and the community vote were both tied, so a steward " +
				"decided: " + arbitration.Rationale,
		}
	}

	// ---- PASS 4: fork. A legitimate, permanent outcome. ----
	//
	// Not a failure and not a "pending" state. §7.18.1: "Forking is legitimate
	// and permanent ... A fork is not a failure to be resolved later; it is the
	// outcome when resolution is genuinely ambiguous."
	//
	// And note what this returns: BOTH versions, with the losers in Falses. The
	// last thing this ladder may do is pick a winner by recency and move on,
	// which is why Winner is nil here.
	return Resolution{
		Stage:  StageFork,
		Winner: nil,
		Falses: ordered,
		Why: "genuinely ambiguous: both versions are kept with a divergence " +
			"marker, because 7.18.1 makes forking the correct outcome rather " +
			"than a last-write-wins failure",
	}
}

// tally sums weighted votes on each side.
func tally(votes []LadderVote) (keep, discard float64) {
	for _, v := range votes {
		w := v.Weight
		if w < 0 {
			// A negative weight would let a voter SUBTRACT from a side, turning a
			// small hostile tally into a large hostile one. Clamped: a vote
			// carries weight, it does not vote against the act of voting.
			w = 0
		}
		if v.Keep {
			keep += w
		} else {
			discard += w
		}
	}
	return keep, discard
}

// timeBounds returns the oldest and newest origin timestamps.
//
// A zero time is skipped: a version whose OriginatedAt was never set (an
// imported change, say) would otherwise define "oldest" as year 1 and collapse
// every real timestamp into the top 0.01 of the range, making recency
// undiscriminating for all the versions that DO have timestamps.
func timeBounds(versions []Version) (oldest, newest time.Time) {
	var seen bool
	for _, v := range versions {
		if v.OriginatedAt.IsZero() {
			continue
		}
		if !seen {
			oldest, newest, seen = v.OriginatedAt, v.OriginatedAt, true
			continue
		}
		if v.OriginatedAt.Before(oldest) {
			oldest = v.OriginatedAt
		}
		if v.OriginatedAt.After(newest) {
			newest = v.OriginatedAt
		}
	}
	if !seen {
		return time.Time{}, time.Time{}
	}
	return oldest, newest
}

// sideName names the winning side, for a human-readable rationale.
func sideName(keep bool) string {
	if keep {
		return "keep"
	}
	return "discard"
}

// formatWeight renders the deciding side's weight for the rationale string. Two
// decimal places: enough for a human, and an audit surface should not imply
// precision it does not have.
func formatWeight(keep bool, keepW, discardW float64) string {
	if keep {
		return strconv.FormatFloat(keepW, 'f', 2, 64)
	}
	return strconv.FormatFloat(discardW, 'f', 2, 64)
}
