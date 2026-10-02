package scene

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Partial-date validation (SPEC §7.26 phase B).
//
// The property under test is not "does it parse a date" -- that is `time.Parse`'s job and calling it
// is the point. The properties are:
//
//  1. EVERY PRECISION IS ACCEPTED, and each reports its own precision. A validator that demanded a full
//     date would reject the exact input migration 42 was built to store.
//  2. WELL-FORMATTED BUT NON-EXISTENT DATES ARE REJECTED. This is what a regex gets wrong, and it is
//     the reason the validator is in Go rather than a CHECK constraint.
//  3. A MALFORMED DATE IS AN ERROR, NOT SILENTLY NON-MATCHING. The failure mode being prevented is a
//     stored `2024-13-45` that the duplicate check compares as a string and therefore never matches
//     anything, so the check is quietly disabled for that scene and the author has no way to find out.
//  4. ABSENT IS NOT AN ERROR. Clearing a form field has to work.

func ptrDate(s string) *string { return &s }

// Every precision the stored format allows, each with the precision it must report. The two
// multi-precision cases are the ones that matter: they are the input migration 42 exists to keep.
func TestEveryPrecisionIsAcceptedAndReported(t *testing.T) {
	cases := []struct {
		in        string
		precision DatePrecision
		want      string
		year      int
		month     int
		day       int
	}{
		{"2024", PrecisionYear, "2024", 2024, 0, 0},
		{"2024-06", PrecisionMonth, "2024-06", 2024, 6, 0},
		{"2024-06-01", PrecisionDay, "2024-06-01", 2024, 6, 1},
		// A single-digit year is not a precision, it is a typo, and it is rejected below.
		{"0001", PrecisionYear, "0001", 1, 0, 0},
		{"9999", PrecisionYear, "9999", 9999, 0, 0},
		// Leap day, at full precision.
		{"2024-02-29", PrecisionDay, "2024-02-29", 2024, 2, 29},
	}

	for _, c := range cases {
		got, err := ParsePartialDate(ptrDate(c.in))
		require.NoError(t, err, "%q must be accepted", c.in)
		assert.Equal(t, c.precision, got.Precision, "%q precision", c.in)
		assert.Equal(t, c.want, got.String(), "%q round-trips to the stored form", c.in)
		assert.Equal(t, c.year, got.Year, "%q year", c.in)
		assert.Equal(t, c.month, got.Month, "%q month", c.in)
		assert.Equal(t, c.day, got.Day, "%q day", c.in)
	}
}

// THE CALENDAR RULES. A regex accepts every one of these, which is the entire argument for doing this
// in Go rather than as a CHECK constraint: a constraint that only LOOKS like validation fails open,
// and it fails open on exactly the inputs that matter.
func TestWellFormattedButNonExistentDatesAreRejected(t *testing.T) {
	bad := []struct {
		in  string
		why string
	}{
		{"2024-13-01", "month 13"},
		{"2024-00-01", "month 0"},
		{"2024-06-00", "day 0"},
		{"2024-06-32", "day 32"},
		{"2024-02-30", "February 30th"},
		{"2024-04-31", "April has 30 days"},
		{"2023-02-29", "2023 is not a leap year"},
		{"1900-02-29", "1900 is a century but not divisible by 400"},
		{"2024-11-31", "November has 30 days"},
		// 2100 is a century and not divisible by 400, so not a leap year.
		{"2100-02-29", "2100 is not a leap year"},
	}

	for _, c := range bad {
		got, err := ParsePartialDate(ptrDate(c.in))
		assert.Error(t, err, "%q (%s) must be rejected, not stored", c.in, c.why)
		assert.Equal(t, PrecisionNone, got.Precision,
			"%q (%s) must not return a usable date alongside its error", c.in, c.why)
	}
}

// The leap-year rule is the one with four cases, and getting the century exception wrong is the classic
// bug -- so each boundary is asserted rather than one representative value.
func TestTheLeapYearRuleHasItsFourCases(t *testing.T) {
	leap := []string{"2024-02-29", "2000-02-29", "1600-02-29"}
	notLeap := []string{"2023-02-29", "1900-02-29", "2100-02-29", "2200-02-29"}

	for _, d := range leap {
		_, err := ParsePartialDate(ptrDate(d))
		assert.NoError(t, err, "%s is a leap year", d)
	}
	for _, d := range notLeap {
		_, err := ParsePartialDate(ptrDate(d))
		assert.Error(t, err, "%s is not a leap year", d)
	}
}

// THE FORMAT RULES. Zero-padding is required, because the stored form and the duplicate check's
// string comparison both depend on it: `2024-6-1` would not agree with `2024-06-01` even though they
// are the same day.
func TestMalformedFormatsAreRejected(t *testing.T) {
	bad := []string{
		"2024-6-1",             // not zero-padded -- would silently never match a stored 2024-06-01
		"2024-6",               // same, at month precision
		"24-06-01",             // two-digit year: ambiguous, and a form has room for four
		"2024/06/01",           // slash separator: a plausible typo, and reinterpreting it would be worse
		"2024-06-01T00:00:00Z", // a timestamp, not a date
		"garbage",
		"2024--06",
		"2024-06-",
		"-2024",
		"2024-06-01-02",
		"2024 06 01",
		"2024-06-01 ", // trailing space is TRIMMED, so this one is legal -- see below
	}

	for _, c := range bad[:len(bad)-1] {
		_, err := ParsePartialDate(ptrDate(c))
		assert.Error(t, err, "%q must be rejected", c)
	}

	// The last entry is the exception, asserted separately so the intent is visible rather than
	// buried in the table above: a padded form field is trimmed, not refused, because a refusal that
	// does not say which character is wrong is worse than storing the date the user clearly meant.
	padded := bad[len(bad)-1]
	got, err := ParsePartialDate(ptrDate(padded))
	require.NoError(t, err, "a padded value is trimmed, not rejected")
	assert.Equal(t, "2024-06-01", got.String())
}

// ABSENT IS NOT AN ERROR. A blank form field means "no date", and the duplicate check already treats
// an empty date as absent. Making it an error would make it impossible to clear a field.
func TestAnAbsentDateIsNotAnError(t *testing.T) {
	for _, in := range []*string{nil, ptrDate(""), ptrDate("   "), ptrDate("\t")} {
		got, err := ParsePartialDate(in)
		require.NoError(t, err, "absent is not invalid")
		assert.Equal(t, PrecisionNone, got.Precision)
		assert.Equal(t, "", got.String(), "an absent date round-trips to an absent date")
	}
}

// The zero value is safe, not the year zero -- a caller that forgets to check for absence gets "no
// date", which is the direction that cannot create a bogus row.
func TestTheZeroValueIsAbsence(t *testing.T) {
	var d PartialDate
	assert.Equal(t, PrecisionNone, d.Precision)
	assert.Equal(t, "", d.String())
	assert.False(t, d.AgreesWith(PartialDate{Precision: PrecisionYear, Year: 2024}),
		"an absent date agrees with nothing, including another absent date")
}

// The Go twin of the duplicate check's precision comparison, asserted against the same examples the
// SQL comment uses. If these two ever disagree the check is wrong in a way no single test catches.
func TestAgreesWithMatchesTheQuerysPrecisionRule(t *testing.T) {
	mustParse := func(s string) PartialDate {
		d, err := ParsePartialDate(ptrDate(s))
		require.NoError(t, err)
		return d
	}

	day := mustParse("2024-06-01")
	month := mustParse("2024-06")
	year := mustParse("2024")
	otherMonth := mustParse("2024-07-01")
	otherDay := mustParse("2024-06-02")
	nextYear := mustParse("2025-06-01")

	// Agree to the SHORTER precision.
	assert.True(t, day.AgreesWith(month), "2024-06-01 and 2024-06 agree to the month")
	assert.True(t, month.AgreesWith(day), "and the comparison is symmetric")
	assert.True(t, day.AgreesWith(year), "2024-06-01 and 2024 agree to the year")
	assert.True(t, year.AgreesWith(day), "and symmetrically")

	// A DIFFERENT year is never a match, even at the loosest precision. This is the false-merge
	// guard: agreeing on the year alone would call two different films of one year duplicates.
	assert.False(t, day.AgreesWith(nextYear), "a different year is not the same date")
	assert.False(t, year.AgreesWith(nextYear))

	// A different month is not a match once both sides state a month.
	assert.False(t, day.AgreesWith(otherMonth))
	assert.False(t, month.AgreesWith(otherMonth))

	// A different day is not a match only when BOTH sides state a day. `2024-06` knows no day, so it
	// agrees with every day in June -- which is the honest answer, not a bug.
	assert.False(t, day.AgreesWith(otherDay), "two full dates on different days differ")
	assert.True(t, month.AgreesWith(otherDay), "a month-precision date knows no day, so it agrees")

	// Reflexive, and agreement with an identical value.
	assert.True(t, day.AgreesWith(day))
	assert.True(t, month.AgreesWith(month))
}

// The error message has to be actionable. "invalid date" tells an author nothing, and a validation
// error nobody can act on is one people route around.
func TestTheErrorNamesTheAcceptedShapes(t *testing.T) {
	_, err := ParsePartialDate(ptrDate("2024-6-1"))
	require.Error(t, err)
	msg := err.Error()
	for _, want := range []string{"2024-6-1", "YYYY", "YYYY-MM", "YYYY-MM-DD"} {
		assert.Contains(t, msg, want,
			"the message must name both the offending value and the shapes that would be accepted")
	}
}

// A calendar failure is a DIFFERENT error from a format failure, and the distinction is worth keeping:
// a month of 13 is a typo, while a well-formed non-existent day is usually a wrong assumption about a
// release date. Both are rejected, but the messages should not read identically.
func TestFormatAndCalendarFailuresReadDifferently(t *testing.T) {
	_, formatErr := ParsePartialDate(ptrDate("2024-6-1"))
	require.Error(t, formatErr)
	_, calendarErr := ParsePartialDate(ptrDate("2024-02-31"))
	require.Error(t, calendarErr)

	assert.Contains(t, formatErr.Error(), "not a valid partial date")
	assert.Contains(t, calendarErr.Error(), "not a real date")
	assert.NotEqual(t, formatErr.Error(), calendarErr.Error())
}
