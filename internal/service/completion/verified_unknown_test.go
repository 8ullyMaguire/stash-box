package completion

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestASuppressibleReasonRemovesTheGapAndANonSuppressibleOneDoesNot is Gate 2 of
// docs/plan/phase-3a-curation-completeness.md, and it is the single most important
// test in this file.
//
// §7.24.1 in its own words: "'Birthdate is not publicly knowable' and 'birthdate
// exists but nobody has looked' are different facts, and the second must stay
// farmable. A free-text reason collapses them."
//
// So the assertion is written as two OBSERVATIONS about the same entity, differing in
// one value, and it fails if the implementation collapses them. If it ever does, the
// cost is not a cosmetic confusion: an honest "nobody has checked this" would be
// scored as "there is nothing to find", the gap would leave every queue, and the
// highest-value work in the system would become invisible while still unpaid.
func TestASuppressibleReasonRemovesTheGapAndANonSuppressibleOneDoesNot(t *testing.T) {
	// The fixture earns REAL weight, not just the zero-weight name.
	//
	// A first version of this test used `map[Field]bool{FieldName: true}` only, and
	// then asserted `got.Score > base.Score`. That assertion cannot fail -- FieldName
	// carries weight 0 by design ("name is NOT NULL"), so the numerator is 0 and the
	// score is 0 with or without a suppression. The test failed for a reason that had
	// nothing to do with the behaviour under test: 0 is not greater than 0.
	//
	// Aliases are worth 10, which is a real numerator, so a suppression has something
	// to divide.
	base, err := Score(EntityPerformer, map[Field]bool{
		FieldName:    true,
		FieldAliases: true,
	})
	require.NoError(t, err)
	require.Greater(t, base.Earned, 0, "the fixture must earn non-zero weight")
	require.Contains(t, base.Missing, FieldBirthdate, "the fixture must start with a real gap")

	t.Run("not_publicly_knowable suppresses", func(t *testing.T) {
		got := ResultFromScore(base, []Verification{{Field: FieldBirthdate, Reason: ReasonNotPubliclyKnowable}})

		assert.NotContains(t, got.Missing, FieldBirthdate,
			"a confirmed-unknown field must leave the missing list")
		assert.NotContains(t, got.Unsuppressed, FieldBirthdate,
			"and must not remain actionable")
		assert.Equal(t, base.Total-15, got.Total,
			"the birthdate's weight (15) leaves the denominator, exactly")
		assert.Equal(t, base.Earned, got.Earned,
			"suppression changes no earned weight: the field is still unknown")
		assert.Greater(t, got.Score, base.Score,
			"so the score rises rather than being recomputed against a smaller total "+
				"with the same numerator")
	})

	t.Run("not_yet_looked does not suppress", func(t *testing.T) {
		got := ResultFromScore(base, []Verification{{Field: FieldBirthdate, Reason: ReasonNotYetLooked}})

		assert.Contains(t, got.Missing, FieldBirthdate,
			"'nobody has looked' is the honest open state and the gap STAYS")
		assert.Contains(t, got.Unsuppressed, FieldBirthdate,
			"and it stays actionable, which is what keeps it farmable")
		assert.Equal(t, base.Total, got.Total, "nothing leaves the denominator")
		assert.Equal(t, base.Score, got.Score, "and the score does not move")
	})

	// The point of writing both in one test: they are two readings of ONE assertion
	// differing in one value, so a reviewer can see the behaviour split without
	// opening the implementation.
	t.Run("the two reasons differ in exactly one value", func(t *testing.T) {
		a := ReasonNotPubliclyKnowable
		b := ReasonNotYetLooked
		assert.NotEqual(t, a, b, "they must be distinct codes")
		assert.True(t, a.Suppresses())
		assert.False(t, b.Suppresses())
	})
}

// TestSuppressesImpliesKnown is the property that makes the scoring loop's single
// Suppresses() check sufficient.
//
// Mutation V4 removed the `!a.Reason.Known() ||` clause from the loop and the suite
// stayed green. That is only acceptable because the clause was dead: nothing can
// suppress without also being known, so `if !a.Reason.Suppresses()` alone gives the
// same answer for every possible reason code. Written as a test because that is what
// turns "the mutant survived" from a shrug into a fact about the code.
func TestSuppressesImpliesKnown(t *testing.T) {
	candidates := []string{
		"", "not_publicly_knowable", "not_yet_looked", "unknown",
		"NOT_PUBLICLY_KNOWABLE", "not publicly knowable", "not_yet_looked ",
		"nope", "not_publicly_knowable" + string(rune(10)),
		string(rune(9)) + "not_publicly_knowable", "Not_Publicly_Knowable",
	}
	for _, c := range candidates {
		r := ReasonCode(c)
		if r.Suppresses() && !r.Known() {
			t.Errorf("%q suppresses but is not known: the loop would need both checks", c)
		}
	}
	// And the converse direction, which is the one that actually matters: an unknown
	// code must not suppress.
	for _, c := range []string{"", "unknown", "nope", "NOT_PUBLICLY_KNOWABLE"} {
		assert.False(t, ReasonCode(c).Suppresses(),
			"an unrecognised code must fall on the safe side")
	}
}

// TestAnUnknownReasonCodeSuppressesNothing covers the direction that would silently
// mark unanswerable work as complete. A code this binary has never seen is far more
// likely to be a new kind of "nobody has looked" than a new kind of "there is
// nothing there", so the default has to be "nothing".
func TestAnUnknownReasonCodeSuppressesNothing(t *testing.T) {
	base, err := Score(EntityPerformer, map[Field]bool{FieldName: true, FieldAliases: true})
	require.NoError(t, err)

	got := ResultFromScore(base, []Verification{{Field: FieldBirthdate, Reason: "not_a_reason_we_know"}})

	assert.Contains(t, got.Missing, FieldBirthdate)
	assert.Equal(t, base.Total, got.Total)
	assert.Equal(t, base.Score, got.Score)
	assert.False(t, ReasonCode("not_a_reason_we_know").Known())
}

// TestASuppressedFieldIsStillUnknown is the distinction §7.24.1 turns on. A
// suppressed field is NOT present: it left the missing list because the instance
// should stop measuring itself against it, not because anybody filled it in. If a
// caller cannot tell those apart, a UI will show a performer as complete on a field
// nobody ever entered.
func TestASuppressedFieldIsStillUnknown(t *testing.T) {
	base, err := Score(EntityPerformer, map[Field]bool{FieldName: true, FieldAliases: true})
	require.NoError(t, err)

	got := ResultFromScore(base, []Verification{{Field: FieldBirthdate, Reason: ReasonNotPubliclyKnowable}})

	assert.NotContains(t, got.Missing, FieldBirthdate)
	assert.Equal(t, base.Earned, got.Earned,
		"no weight was earned, so nothing about the field was learned")
	assert.Less(t, got.Earned, got.Total)
	assert.NotEqual(t, 100, got.Score,
		"the entity is not complete: the birthdate is still unknown")
}

// TestSuppressionOfAnAlreadyPresentFieldIsANoOp covers the input a caller gets wrong:
// asserting "unknown" about a field that has a value. Nothing should change, because
// there was no gap to remove.
func TestSuppressionOfAnAlreadyPresentFieldIsANoOp(t *testing.T) {
	present, err := Score(EntityPerformer, map[Field]bool{FieldName: true, FieldBirthdate: true})
	require.NoError(t, err)

	got := ResultFromScore(present, []Verification{{Field: FieldBirthdate, Reason: ReasonNotPubliclyKnowable}})

	assert.Equal(t, present.Missing, got.Missing)
	assert.Equal(t, present.Total, got.Total)
	assert.Equal(t, present.Score, got.Score)
	assert.Equal(t, present.Earned, got.Earned)
}

// TestEveryFieldSuppressedScores100 is the boundary. An entity whose every scored gap
// is unknowable IS complete, and Total legitimately reaches 0 — percent() returns 100
// rather than dividing by zero. Written because it is the input that would panic if
// percent() did not guard, and a panic in somebody else's request is the cost.
func TestEveryFieldSuppressedScores100(t *testing.T) {
	// Only the zero-weight name is present, so EVERY scored field is a gap and
	// suppressing all of them is possible.
	//
	// An earlier version of this test also set FieldAliases "for a real numerator",
	// which is right for Gate 2 and wrong here: aliases would stay in the denominator
	// and Total would land on 10, not 0. The assertion was describing my fixture
	// rather than the behaviour, and it is the same class of mistake as the zero-
	// numerator one.
	base, err := Score(EntityPerformer, map[Field]bool{FieldName: true})
	require.NoError(t, err)
	require.NotEmpty(t, base.Missing)
	require.Equal(t, 0, base.Earned)

	all := make([]Verification, 0, len(base.Missing))
	for _, f := range base.Missing {
		all = append(all, Verification{Field: f, Reason: ReasonNotPubliclyKnowable})
	}

	got := ResultFromScore(base, all)

	assert.Empty(t, got.Missing)
	assert.Empty(t, got.Unsuppressed)
	assert.Equal(t, 0, got.Total,
		"every scored field was suppressed, so the denominator is empty")
	assert.Equal(t, 100, got.Score,
		"an entity whose every gap is unknowable IS complete -- and this is the "+
			"input that would divide by zero if percent() did not guard")
}

// TestSuppressionsAreAppliedTogetherNotJustTheFirstOne catches an implementation that
// returns on finding the first match. Two assertions, both must apply.
func TestSuppressionsAreAppliedTogetherNotJustTheFirstOne(t *testing.T) {
	base, err := Score(EntityPerformer, map[Field]bool{FieldName: true, FieldAliases: true})
	require.NoError(t, err)

	got := ResultFromScore(base, []Verification{
		{Field: FieldBirthdate, Reason: ReasonNotPubliclyKnowable},
		{Field: FieldCountry, Reason: ReasonNotPubliclyKnowable},
	})

	assert.NotContains(t, got.Missing, FieldBirthdate)
	assert.NotContains(t, got.Missing, FieldCountry)
	assert.Len(t, got.Missing, len(base.Missing)-2,
		"exactly the two asserted fields leave, not one")
}

// TestAnUnscoredFieldCannotBeSuppressed is the arithmetic guard. The overlay subtracts
// a field's weight, and a field the entity type does not score has no weight; if that
// zero were subtracted from a Total that never counted it, Total would drift negative
// and percent() would return nonsense.
func TestAnUnscoredFieldCannotBeSuppressed(t *testing.T) {
	base, err := Score(EntityPerformer, map[Field]bool{FieldName: true, FieldAliases: true})
	require.NoError(t, err)
	// FieldDate is a scene field. A performer score never counts it.
	require.False(t, FieldDate.ValidFor(EntityPerformer))

	got := ResultFromScore(base, []Verification{{Field: FieldDate, Reason: ReasonNotPubliclyKnowable}})

	assert.GreaterOrEqual(t, got.Total, 0, "Total must not go negative")
	assert.Equal(t, base.Missing, got.Missing,
		"a field that was never missing cannot stop being missing")
}

// TestTheUnsuppressedListIsAlwaysASubsetOfMissing is the invariant a quest builder
// depends on: "what is missing" and "what is still actionable" cannot disagree.
func TestTheUnsuppressedListIsAlwaysASubsetOfMissing(t *testing.T) {
	base, err := Score(EntityStudio, map[Field]bool{FieldName: true, FieldDetails: true})
	require.NoError(t, err)

	got := ResultFromScore(base, []Verification{
		{Field: FieldURLs, Reason: ReasonNotPubliclyKnowable},
		{Field: FieldParentStudio, Reason: ReasonNotYetLooked},
	})

	for _, f := range got.Unsuppressed {
		assert.Contains(t, got.Missing, f,
			"a field cannot be actionable while not missing")
	}
	assert.NotEmpty(t, got.Unsuppressed)
	// A non-suppressing assertion leaves its field in BOTH lists, which is the whole
	// difference from a suppressing one.
	assert.Contains(t, got.Unsuppressed, FieldParentStudio)
	assert.NotContains(t, got.Missing, FieldURLs)
}
