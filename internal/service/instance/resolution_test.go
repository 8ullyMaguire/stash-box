package instance

import (
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Phase 4 Step 4 unit tests: the resolution ladder of SPEC §7.18.1.
//
// "Conflicts resolve in this order, and the order is the specification:
//  recency plus trust weight, then community vote, then steward arbitration,
//  then fork."
//
// The DB-backed half is change_resolution_integration_test.go. The ladder itself
// is pure, which is what makes its ORDER testable without a database: a test that
// can only observe the winner cannot tell which pass decided it, and which pass
// decided it is the entire requirement.

var base = time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

// ver builds a version.
func ver(id string, instance string, at time.Time, trust float64) Version {
	return Version{
		ChangeID:            uuid.Must(uuid.FromString(id)),
		OriginatingInstance: uuid.Must(uuid.FromString(instance)),
		EntityType:          "scene",
		EntityID:            uuid.Must(uuid.FromString("11111111-1111-4111-8111-111111111111")),
		OriginatedAt:        at,
		TrustWeight:         trust,
	}
}

// UUIDs for two fixed versions, so tests read as the two sides of a conflict.
const (
	idA = "00000000-0000-4000-8000-0000000000aa"
	idB = "00000000-0000-4000-8000-0000000000bb"
	idC = "00000000-0000-4000-8000-0000000000cc"

	instA = "00000000-0000-4000-8000-0000000000a1"
	instB = "00000000-0000-4000-8000-0000000000b1"
	instC = "00000000-0000-4000-8000-0000000000c1"
)

// THE ORDER TEST the plan names: TestConflictResolutionFollowsTheSpecifiedOrder.
//
// Walks the ladder end to end and asserts that each pass is reached ONLY when
// the ones above it could not decide. Every rung is exercised with the
// lower rungs' inputs absent, so a pass that decided "for free" would be caught.
func TestConflictResolutionFollowsTheSpecifiedOrder(t *testing.T) {
	// Rung 1: recency plus trust weight. A fresh, high-trust version against a
	// stale one, with NO votes and NO arbitration available.
	t.Run("recency decides when nothing else is present", func(t *testing.T) {
		fresh := ver(idA, instA, base.Add(time.Hour), 0.5)
		stale := ver(idB, instB, base.Add(-48*time.Hour), 0.5)

		got := ResolveConflict([]Version{fresh, stale}, nil, nil)

		assert.Equal(t, StageRecency, got.Stage)
		require.NotNil(t, got.Winner)
		assert.Equal(t, uuid.Must(uuid.FromString(idA)), got.Winner.ChangeID)
		assert.NotEmpty(t, got.Why)
		assert.Empty(t, got.Falses, "a recency win keeps one version, not both")
	})

	// Rung 2: the community vote, reached only because recency TIED. A
	// decisive community vote for the OLDER version must win: §7.18.1's ladder is
	// ordered by authority, and the vote is the second pass precisely because
	// recency is not entitled to break its own tie.
	t.Run("community vote decides a recency tie", func(t *testing.T) {
		// Identical timestamps and identical trust: a genuine tie, and one the
		// ChangeID tiebreak alone must not decide.
		tiedA := ver(idA, instA, base, 0.5)
		tiedB := ver(idB, instB, base, 0.5)

		votes := []LadderVote{
			{VoterUserID: uuid.Must(uuid.NewV7()), Keep: false, Weight: 5}, // discard A
			{VoterUserID: uuid.Must(uuid.NewV7()), Keep: false, Weight: 5},
			{VoterUserID: uuid.Must(uuid.NewV7()), Keep: true, Weight: 1}, // keep A
		}
		// Discard carries more weight than keep, so the "discard" side wins --
		// and the resolver must report a winner even though the vote favoured
		// whichever version it picks.
		got := ResolveConflict([]Version{tiedA, tiedB}, votes, nil)

		assert.Equal(t, StageCommunityVote, got.Stage,
			"a decisive community vote must be the deciding pass, not a tiebreak "+
				"the ladder skipped")
		require.NotNil(t, got.Winner)
	})

	// A community vote that is ITSELF tied must fall through, not decide.
	t.Run("a tied community vote falls through to arbitration", func(t *testing.T) {
		tiedA := ver(idA, instA, base, 0.5)
		tiedB := ver(idB, instB, base, 0.5)

		// Keep 5, discard 5: tied, so the vote decides nothing.
		votes := []LadderVote{
			{VoterUserID: uuid.Must(uuid.NewV7()), Keep: true, Weight: 5},
			{VoterUserID: uuid.Must(uuid.NewV7()), Keep: false, Weight: 5},
		}
		arb := &LadderArbitration{
			StewardUserID: uuid.Must(uuid.NewV7()),
			KeepVersion:   true,
			Rationale:     "the original edit was better sourced",
		}
		got := ResolveConflict([]Version{tiedA, tiedB}, votes, arb)

		assert.Equal(t, StageStewardArbitration, got.Stage,
			"a tied vote must not decide: 7.18.1 puts arbitration AFTER the vote, "+
				"and a vote that cannot decide is exactly when a steward is needed")
		require.NotNil(t, got.Winner)
		assert.Equal(t, uuid.Must(uuid.FromString(idA)), got.Winner.ChangeID,
			"the steward kept version A")
	})

	// Rung 4: fork, when nothing above can decide.
	t.Run("fork is reached only when everything above is tied", func(t *testing.T) {
		tiedA := ver(idA, instA, base, 0.5)
		tiedB := ver(idB, instB, base, 0.5)

		// No votes at all, no arbitration.
		got := ResolveConflict([]Version{tiedA, tiedB}, nil, nil)

		assert.Equal(t, StageFork, got.Stage)
		assert.Nil(t, got.Winner, "a fork has NO single winner: both versions are kept")
		assert.Len(t, got.Falses, 2,
			"and both are retained, which is what 7.18.1 requires of a fork")
	})

	// R2's survivor: a community vote that would have decided must NOT be
	// consulted while pass 1 is still capable of deciding. The order test above
	// exercises each rung, but always with the LOWER rungs' inputs ABSENT, so a
	// ladder that asked the community first would satisfy every one of them.
	//
	// This is the case that distinguishes the two, and it is the exact shape of
	// the ordering requirement: §7.18.1's ladder is ordered by AUTHORITY, so a
	// decisive vote must not pre-empt a decisive recency outcome.
	t.Run("a decisive community vote does not pre-empt a decisive recency win", func(t *testing.T) {
		// Two versions, year apart: pass 1 decides decisively.
		fresh := ver(idA, instA, base.Add(365*24*time.Hour), 0.5)
		stale := ver(idB, instB, base, 0.5)

		// A community vote that overwhelmingly favours the STALE version. If the
		// ladder asked the vote first, the stale version would win; §7.18.1's order
		// says pass 1 decides before the vote is ever read.
		votes := []LadderVote{
			{VoterUserID: uuid.Must(uuid.NewV7()), Keep: false, Weight: 1},
			{VoterUserID: uuid.Must(uuid.NewV7()), Keep: false, Weight: 1},
			{VoterUserID: uuid.Must(uuid.NewV7()), Keep: false, Weight: 1},
			{VoterUserID: uuid.Must(uuid.NewV7()), Keep: false, Weight: 1},
			{VoterUserID: uuid.Must(uuid.NewV7()), Keep: false, Weight: 1},
			{VoterUserID: uuid.Must(uuid.NewV7()), Keep: false, Weight: 1},
			{VoterUserID: uuid.Must(uuid.NewV7()), Keep: false, Weight: 1},
			{VoterUserID: uuid.Must(uuid.NewV7()), Keep: false, Weight: 1},
		}
		got := ResolveConflict([]Version{fresh, stale}, votes, nil)

		assert.Equal(t, StageRecency, got.Stage,
			"pass 1 decides before the vote is read: 7.18.1's ladder is ordered by "+
				"AUTHORITY, so a vote cannot pre-empt a decisive recency outcome")
		require.NotNil(t, got.Winner)
		assert.Equal(t, fresh.ChangeID, got.Winner.ChangeID)
	})

	// The order is the specification, so assert its SHAPE as well as its
	// behaviour. A reordered ladder would still pass a single-conflict test.
	t.Run("the ladder is declared in the specified order", func(t *testing.T) {
		assert.Equal(t, []ResolutionStage{
			StageRecency,
			StageCommunityVote,
			StageStewardArbitration,
			StageFork,
		}, OrderedStages, "7.18.1's order is part of the specification, and the "+
			"declared ladder is what an operator surface renders")
	})
}

// TestLastWriteNeverWinsSilently -- the plan names this as the critical one, and
// it is: §7.18.1 says hiding a fork "behind a last-write wins is the thing this
// ordering exists to prevent".
//
// A conflict that recency alone resolved, with no divergence marker and no
// community or steward input, is the failure. Two versions with identical
// timestamps and identical trust MUST NOT be settled by picking one.
func TestLastWriteNeverWinsSilently(t *testing.T) {
	t.Run("identical timestamps and trust do not resolve by recency", func(t *testing.T) {
		// The hardest case for a recency-based resolver: there IS no recency
		// difference, and no trust difference either.
		tiedA := ver(idA, instA, base, 0.5)
		tiedB := ver(idB, instB, base, 0.5)

		got := ResolveConflict([]Version{tiedA, tiedB}, nil, nil)

		assert.NotEqual(t, StageRecency, got.Stage,
			"recency must not claim a decision it had no basis for: with identical "+
				"timestamps it is last-write-wins by another name")
		assert.Equal(t, StageFork, got.Stage)
		assert.Len(t, got.Falses, 2, "both versions kept, with a divergence marker")
	})

	t.Run("a conflict decided by recency alone records no divergence", func(t *testing.T) {
		// And the corollary: where recency DOES decide decisively, the losing
		// version is dropped outright rather than retained as a fork. Keeping it
		// would present a resolved conflict as an unresolved one.
		fresh := ver(idA, instA, base.Add(time.Hour), 0.5)
		stale := ver(idB, instB, base.Add(-72*time.Hour), 0.5)

		got := ResolveConflict([]Version{fresh, stale}, nil, nil)

		assert.Equal(t, StageRecency, got.Stage)
		assert.Empty(t, got.Falses,
			"a decisively resolved conflict keeps one version: retaining the loser "+
				"without a divergence marker would be a fork that does not admit to "+
				"being one")
	})

	t.Run("versions within the decisive margin fall through to the community", func(t *testing.T) {
		// THREE versions, and the third is why this works.
		//
		// The decisive margin is measured in SCORE UNITS over the range spanned by
		// the candidates themselves, so it is a fixed FRACTION of that range -- not
		// an absolute duration. A two-candidate conflict therefore ALWAYS has a
		// decisive margin (with only two candidates the newest is at frac 1.0 and
		// the older at frac 0.0, a difference of 1.0), which is correct: two
		// versions one hour apart really are decisively ordered, and the ladder's
		// first rung deciding is the ladder working.
		//
		// Two earlier versions of this assertion got the geometry wrong and the
		// failures said so: a 90s lead in a 90s window is 100% of the range, and a
		// 1ns lead in a 1-hour window is also 100% of the range. Neither is a
		// near-tie. A near-tie needs a THIRD, much older candidate to stretch the
		// range, so that the two contenders occupy adjacent slivers of it.
		ancient := ver(idC, instC, base.Add(-365*24*time.Hour), 0.0)
		nearTieA := ver(idA, instA, base.Add(time.Hour), 0.5)
		nearTieB := ver(idB, instB, base, 0.5)

		votes := []LadderVote{
			{VoterUserID: uuid.Must(uuid.NewV7()), Keep: true, Weight: 8},
		}
		got := ResolveConflict([]Version{ancient, nearTieA, nearTieB}, votes, nil)

		assert.Equal(t, StageCommunityVote, got.Stage,
			"an hour apart inside a year-long range is ~0.01% of the score "+
				"difference, well inside the decisive margin, so the community vote "+
				"must be consulted rather than skipped by the cheap pass")
	})
}

// Trust is a MULTIPLIER on a bounded recency score, not an additive bonus. The
// additive form is the tempting one and it is wrong: it lets a very old change
// from a high-trust user beat a fresh one, which means a stale edit is preserved
// by reputation alone.
func TestTrustSetsTheCeilingAndRecencyOrdersWithinIt(t *testing.T) {
	// A stale change from the most-trusted possible user, against a fresh one
	// from a newcomer.
	staleTrusted := ver(idA, instA, base.Add(-30*24*time.Hour), 1.0)
	freshUntrusted := ver(idB, instB, base, 0.0)

	got := ResolveConflict([]Version{staleTrusted, freshUntrusted}, nil, nil)

	assert.Equal(t, StageRecency, got.Stage)
	require.NotNil(t, got.Winner)
	assert.Equal(t, uuid.Must(uuid.FromString(idB)), got.Winner.ChangeID,
		"a month-old change must not win on trust alone: trust multiplies recency, "+
			"so a stale timestamp still bounds the score")

	// And trust must actually be able to flip a close recency contest, or the
	// multiplier is not doing anything.
	closeOld := ver(idA, instA, base.Add(-time.Hour), 0.0)
	closeNew := ver(idB, instB, base, 1.0)
	got2 := ResolveConflict([]Version{closeOld, closeNew}, nil, nil)
	require.NotNil(t, got2.Winner)
	assert.Equal(t, uuid.Must(uuid.FromString(idB)), got2.Winner.ChangeID,
		"an hour-old change from a fully-trusted user must beat a fresh one from an "+
			"unranked user: that is what 'recency PLUS trust weight' means")
}

// A negative vote weight would let a voter SUBTRACT from a side, turning a small
// hostile tally into a large one. Clamped, not honoured.
func TestAVoteCannotSubtractFromASide(t *testing.T) {
	tiedA := ver(idA, instA, base, 0.5)
	tiedB := ver(idB, instB, base, 0.5)

	// NEGATIVE-ONLY votes, with no real vote on either side. This is the case that
	// distinguishes clamping from honouring, and the earlier version of this test
	// (negatives plus one real keep vote) did NOT distinguish them: unclamped,
	// keep=1 vs discard=-30, and clamped, keep=1 vs discard=0, both decide for
	// `keep`. A test that passes either way is not testing the clamp.
	//
	// Clamped, both sides are 0, so the vote is TIED and falls through to a fork.
	// Unclamped, discard=-30, so discard-keep = -30 and keep-discard = 30 is
	// decisive -- a decision manufactured entirely by hostile negative weights.
	votes := []LadderVote{
		{VoterUserID: uuid.Must(uuid.NewV7()), Keep: false, Weight: -10},
		{VoterUserID: uuid.Must(uuid.NewV7()), Keep: false, Weight: -10},
		{VoterUserID: uuid.Must(uuid.NewV7()), Keep: false, Weight: -10},
	}
	got := ResolveConflict([]Version{tiedA, tiedB}, votes, nil)

	assert.Equal(t, StageFork, got.Stage,
		"negative weights must be clamped to zero, not summed: a hostile voter "+
			"must not be able to swing a tally by voting against the act of voting")
}

// Fewer than two versions is not a conflict, and reporting it as one would claim
// a resolution that never happened.
func TestFewerThanTwoVersionsIsNotAConflict(t *testing.T) {
	got := ResolveConflict(nil, nil, nil)
	assert.Equal(t, StageUnanimous, got.Stage)
	assert.Nil(t, got.Winner)
	assert.NotEmpty(t, got.Why)

	one := ver(idA, instA, base, 0.5)
	got2 := ResolveConflict([]Version{one}, nil, nil)
	assert.Equal(t, StageUnanimous, got2.Stage,
		"one version is not a conflict, and must not be reported as resolved by "+
			"recency")
}

// A zero timestamp must not define "oldest" as year 1, which would collapse every
// real timestamp into the top sliver of the range and make recency
// undiscriminating for exactly the versions that have real timestamps.
func TestAZeroTimestampDoesNotCollapseTheRecencyRange(t *testing.T) {
	stamped := ver(idA, instA, base.Add(time.Hour), 0.5)
	unstamped := ver(idB, instB, time.Time{}, 0.5)

	oldest, newest := timeBounds([]Version{stamped, unstamped})
	assert.Equal(t, base.Add(time.Hour), oldest,
		"a zero time must be skipped, or it defines the range and every real "+
			"timestamp is scored in the top 0.01")
	assert.Equal(t, base.Add(time.Hour), newest)

	// The precise property, and the one that failed first: an unstamped version
	// was scored at the FLOOR, i.e. treated as ancient. That lets a missing
	// timestamp decide the conflict -- the version that failed to record when it
	// happened loses to everything, which is a fabricated recency value, exactly
	// what the recency pass is supposed to avoid.
	//
	// The fix scores an absent timestamp NEUTRALLY (0.5), so an import with no
	// provenance date neither wins nor loses on recency, and trust decides if
	// there is a trust difference. Unknown is not old, and it is not new.
	assert.InDelta(t, 0.5, recencyScore(time.Time{}, base, base.Add(time.Hour)), 1e-9,
		"an unstamped version must score neutrally: unknown provenance is not old")

	// With neutral scoring, the genuinely-stamped recent version wins -- which is
	// right, and is the difference from the floor-scored behaviour.
	got := ResolveConflict([]Version{unstamped, stamped}, nil, nil)
	assert.Equal(t, StageRecency, got.Stage)
	require.NotNil(t, got.Winner)
	assert.Equal(t, stamped.ChangeID, got.Winner.ChangeID,
		"a real recent timestamp must beat a neutral one, not lose to it as if the "+
			"missing date were ancient")
}

// R5's survivor: the tests above shuffle input order, but only across a FULL
// tie, where the result is a fork and the retained set is compared with
// ElementsMatch. A weaker final tiebreak would therefore still pass, because with
// three fully-tied versions the answer is a fork either way and the SET is
// identical.
//
// What distinguishes the tiebreak is a conflict where the tiebreak is reached
// AND a winner is produced: three versions where the top two are decisively ahead
// of the third but exactly tied with each other. The winner must then be the same
// one regardless of input order -- which only holds if the tiebreak is total,
// i.e. keyed on something unique (the ChangeID), not on a field that can repeat
// (the originating instance, trust, timestamp).
func TestTheTiebreakIsTotalSoTheWinnerIsOrderIndependent(t *testing.T) {
	ancient := ver(idC, instC, base.Add(-365*24*time.Hour), 0.0)
	// Two tied candidates, far ahead of the third. They share an ORIGINATING
	// INSTANCE, which is legal (one instance can push two competing changes to the
	// same entity) and is the point: a tiebreak keyed on a field that CAN repeat is
	// not a total order, and this fixture is the only one that shows it. The earlier
	// version used two different instances, so keying on the instance happened to be
	// total for that fixture and the mutation survived.
	tiedA := ver(idA, instA, base, 0.5)
	tiedB := ver(idB, instA, base, 0.5)

	votes := []LadderVote{{VoterUserID: uuid.Must(uuid.NewV7()), Keep: true, Weight: 8}}
	orders := [][]Version{
		{ancient, tiedA, tiedB},
		{tiedB, ancient, tiedA},
		{tiedA, tiedB, ancient},
		{tiedB, tiedA, ancient},
		{ancient, tiedB, tiedA},
		{tiedA, ancient, tiedB},
	}
	seen := make([]string, 0, len(orders))
	for i, in := range orders {
		got := ResolveConflict(in, votes, nil)
		require.Equal(t, StageCommunityVote, got.Stage, "order %d", i)
		require.NotNil(t, got.Winner, "order %d: a decisive vote produces a winner", i)
		seen = append(seen, got.Winner.ChangeID.String())
	}
	// Every ordering must elect the SAME winner. With a non-total tiebreak
	// (e.g. keyed on the originating instance, which repeats here) the sort is
	// not a total order and the winner tracks the input permutation.
	for i, s := range seen {
		assert.Equal(t, seen[0], s,
			"order %d elected a different winner: the tiebreak must be a TOTAL "+
				"order, or the winner tracks the input permutation -- which is an "+
				"arbitrary winner presented as a recency outcome", i)
	}
}

// The ChangeID tiebreak exists so two versions with identical timestamps and
// identical trust have a DEFINED order. Without it, sort.Slice is unstable and
// the "winner" depends on input order -- an arbitrary winner presented as a
// recency outcome. Shuffling the input must not change the answer.
func TestTheResultIsIndependentOfInputOrder(t *testing.T) {
	// Three versions, all identical except their ids: the pathological case.
	a := ver(idA, instA, base, 0.5)
	b := ver(idB, instB, base, 0.5)
	c := ver(idC, instC, base, 0.5)

	orders := [][]Version{
		{a, b, c},
		{c, b, a},
		{b, a, c},
		{c, a, b},
		{b, c, a},
		{a, c, b},
	}
	// All six are a genuine tie, so the answer is a fork -- and the fork's
	// retained set must be the SAME set regardless of order.
	for i, in := range orders {
		got := ResolveConflict(in, nil, nil)
		require.Equal(t, StageFork, got.Stage, "order %d: a full tie must fork", i)
		require.Len(t, got.Falses, 3)

		ids := make([]string, 0, 3)
		for _, v := range got.Falses {
			ids = append(ids, v.ChangeID.String())
		}
		assert.ElementsMatch(t,
			[]string{idA, idB, idC}, ids,
			"order %d: the retained set must not depend on input order, or the "+
				"resolver is picking arbitrarily and calling it recency", i)
	}
}

// Two versions sharing one timestamp have no recency information at all, and the
// resolver must not let that single instant decide the conflict.
func TestASharedTimestampDoesNotDecideByItself(t *testing.T) {
	a := ver(idA, instA, base, 0.0)
	b := ver(idB, instB, base, 1.0)

	// Trust differs, so trust decides here -- which is legitimate, since it is
	// one of the two inputs of pass 1.
	got := ResolveConflict([]Version{a, b}, nil, nil)
	assert.Equal(t, StageRecency, got.Stage)
	require.NotNil(t, got.Winner)
	assert.Equal(t, b.ChangeID, got.Winner.ChangeID)

	// But with trust ALSO equal, the shared timestamp must not decide it.
	a2 := ver(idA, instA, base, 0.5)
	b2 := ver(idB, instB, base, 0.5)
	got2 := ResolveConflict([]Version{a2, b2}, nil, nil)
	assert.Equal(t, StageFork, got2.Stage,
		"a shared timestamp with shared trust is not a recency win: it is a tie, "+
			"and last-write-wins is what 7.18.1 exists to prevent")
}
