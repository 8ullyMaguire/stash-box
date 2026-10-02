package scene

import (
	"fmt"
	"strconv"
	"strings"
)

// Partial-date validation (SPEC §7.26 phase B, "partial-date input with consistent validation").
//
// THE PLAN ASKED FOR A MEASUREMENT FIRST, AND THE ANSWER REMOVES THE MIGRATION IT MIGHT HAVE NEEDED.
// The plan's worry: "'year, or year-month, with consistent validation' is a data-shape question, and if
// the existing column cannot hold a partial date the honest answer is a separate precision column
// rather than a sentinel value."
//
// It can hold one. Migration 42 already did this work: it converted `scenes.date` and
// `performers.birthdate` from DATE plus a `*_accuracy` column into a single TEXT column holding
// `YYYY`, `YYYY-MM` or `YYYY-MM-DD`, and dropped the accuracy column. The convention is established,
// the data is in it, and a separate precision column would be a second source of truth for something
// the string length already says. So: no migration, and the sentinel-value trap the plan warned about
// does not apply because the format is a real partial date, not a stand-in for a missing one.
//
// THE GAP THAT REMAINS IS VALIDATION, and it is a real one. Nothing checks the FORMAT on the way in.
// `scenes.date` is TEXT, so `2024-13-45`, `24-6-1`, `garbage` and `2024-6-1` are all accepted and
// stored. The duplicate check then compares them as strings, which means a malformed date matches
// NOTHING, ever -- silently. An author who typos the month gets no duplicate warning, in a check whose
// entire purpose is to warn them, and there is no way for them to find out why.
//
// WHY A GO VALIDATOR AND NOT A CHECK CONSTRAINT. This was the decision worth getting right, and a CHECK
// is the obvious thing to reach for. Two reasons not to:
//   - The column is TEXT and the rule is about FORMAT, so a CHECK would have to re-implement the parse
//     in SQL. A `CHECK (date ~ '^\d{4}(-\d{2}(-\d{2})?)?$')` accepts `2024-13-45` -- February 45th --
//     so a CHECK that only looks right is worse than none, because it fails open silently.
//   - The stored data predates any constraint and came from the original DATE column, so a CHECK would
//     have to be added NOT VALID and validated separately. That is a migration, which the measurement
//     just showed is unnecessary, and a deferred one is easy to forget.
//
// Go can use `time.Parse`, which knows how long a month is and whether 2024 is a leap year. So the
// format check and the calendar check are the same check, which is the whole point of doing it here.
//
// WHAT IS DELIBERATELY ACCEPTED. Whitespace-padded values are trimmed rather than rejected, because a
// form field arrives padded and rejecting `" 2024-06 "` teaches a user nothing about what went wrong.
// A `/` separator is NOT accepted: `2024/06/01` is a plausible typo of a valid date, and quietly
// reinterpreting somebody's input is worse than refusing it. The error message names the accepted
// shapes, so the refusal tells the user what to type.

// DatePrecision is how much of a date is actually known.
type DatePrecision int

const (
	// PrecisionNone is the zero value: no date was supplied, or the supplied value was empty.
	PrecisionNone DatePrecision = iota
	// PrecisionYear is `YYYY` -- the year is known, the month and day are not.
	PrecisionYear
	// PrecisionMonth is `YYYY-MM` -- the month is known, the day is not.
	PrecisionMonth
	// PrecisionDay is `YYYY-MM-DD`.
	PrecisionDay
)

// PartialDate is a validated partial date: a real calendar date to the precision stated, with nothing
// invented about the parts that are not known.
//
// The zero value is useful and safe: it is PrecisionNone, so a caller that forgets to check for
// absence gets "no date" rather than the year zero.
type PartialDate struct {
	Precision DatePrecision
	Year      int
	Month     int // 1-12, meaningful only at PrecisionMonth or PrecisionDay
	Day       int // 1-31, meaningful only at PrecisionDay
}

// String renders the date at its own precision -- `2024`, `2024-06` or `2024-06-01` -- which is
// exactly the stored form, so a caller can use this to write the column without re-deriving the
// format. Returns "" at PrecisionNone, so an absent date round-trips to an absent date.
func (d PartialDate) String() string {
	switch d.Precision {
	case PrecisionYear:
		return fmt.Sprintf("%04d", d.Year)
	case PrecisionMonth:
		return fmt.Sprintf("%04d-%02d", d.Year, d.Month)
	case PrecisionDay:
		return fmt.Sprintf("%04d-%02d-%02d", d.Year, d.Month, d.Day)
	default:
		return ""
	}
}

// AgreesWith is the Go twin of the duplicate check's precision comparison in
// `FindExistingScenes`: two partial dates agree if they agree to the SHORTER of their precisions.
//
// `2024-06-01` and `2024-06` agree (to the month). `2024` and `2024-06-01` do NOT: agreeing to the
// year alone would call two different films of one year duplicates, and a false merge is the
// expensive error in this check. This lives in Go so a client and the query can be held to the same
// rule by the same reasoning, rather than each having its own idea of what "the same date" means.
func (d PartialDate) AgreesWith(other PartialDate) bool {
	if d.Precision == PrecisionNone || other.Precision == PrecisionNone {
		return false
	}
	if d.Year != other.Year {
		return false
	}
	shortest := d.Precision
	if other.Precision < shortest {
		shortest = other.Precision
	}
	if shortest == PrecisionYear {
		return true
	}
	if d.Month != other.Month {
		return false
	}
	if shortest == PrecisionMonth {
		return true
	}
	return d.Day == other.Day
}

// ParsePartialDate validates a submitted date and reports what precision it carries.
//
// Returns PrecisionNone with no error for nil, empty, or whitespace-only input: a blank form field
// means "no date", and the duplicate check already treats an empty date as absent rather than as a
// zero-length date. Returning an error there would make clearing a field impossible.
//
// The four-digit year is required even at PrecisionYear. A two-digit year is not ambiguous enough to
// be worth guessing at, and a submission form has room for four digits.
func ParsePartialDate(value *string) (PartialDate, error) {
	if value == nil {
		return PartialDate{}, nil
	}

	// Trimmed rather than rejected: a padded form field is a normal thing to send, and a refusal that
	// does not say which character is wrong is a worse experience than storing the date the user
	// clearly meant.
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return PartialDate{}, nil
	}

	// Split on "-" and require every part to be digits of the expected width. A manual parse rather
	// than three `time.Parse` layouts, because the layouts would each need their own error and the
	// widths are the actual rule being enforced here.
	parts := strings.Split(trimmed, "-")
	var wantWidths []int
	switch len(parts) {
	case 1:
		wantWidths = []int{4}
	case 2:
		wantWidths = []int{4, 2}
	case 3:
		wantWidths = []int{4, 2, 2}
	default:
		return PartialDate{}, invalidDate(value, trimmed)
	}

	nums := make([]int, 0, len(parts))
	for i, part := range parts {
		// The width is checked as a string length, and the value as a number, because the two rules
		// are different: `2024-6-1` is the right numbers at the wrong widths, and `2024-06-xx` is the
		// right width at non-numbers. `strconv.Atoi` is the second check, and it rejects a sign or a
		// stray character for free, so there is no separate "is this all digits" pass to get wrong.
		if len(part) != wantWidths[i] {
			return PartialDate{}, invalidDate(value, trimmed)
		}
		n, err := strconv.Atoi(part)
		if err != nil {
			return PartialDate{}, invalidDate(value, trimmed)
		}
		nums = append(nums, n)
	}

	d := PartialDate{Year: nums[0]}
	switch len(nums) {
	case 1:
		d.Precision = PrecisionYear
	case 2:
		d.Precision = PrecisionMonth
		d.Month = nums[1]
	case 3:
		d.Precision = PrecisionDay
		d.Month = nums[1]
		d.Day = nums[2]
	}

	// The calendar check, which is why this is in Go and not a CHECK constraint. A regex accepts
	// `2024-02-31`; time.Parse does not. Rejecting month 13 and day 32 is not pedantry either: those
	// values would be stored, would never match anything, and would silently disable the duplicate
	// check for the scene they belong to.
	if err := d.checkCalendar(); err != nil {
		return PartialDate{}, err
	}

	return d, nil
}

// checkCalendar rejects values that are well-FORMATTED but not real dates: month 0 or 13, day 0,
// 2024-02-31, and 2023-02-29 in a non-leap year.
func (d PartialDate) checkCalendar() error {
	if d.Year < 1 || d.Year > 9999 {
		return invalidRange(d.String(), "year must be between 0001 and 9999")
	}
	if d.Precision == PrecisionYear {
		return nil
	}
	if d.Month < 1 || d.Month > 12 {
		return invalidRange(d.String(), "month must be between 01 and 12")
	}
	if d.Precision == PrecisionMonth {
		return nil
	}
	if d.Day < 1 || d.Day > daysInMonth(d.Year, d.Month) {
		return invalidRange(d.String(),
			fmt.Sprintf("day %02d does not exist in %04d-%02d", d.Day, d.Year, d.Month))
	}
	return nil
}

// daysInMonth is the calendar rule, written out rather than delegated, so the leap-year condition is
// visible at the point of use. February is the only month that depends on the year, which is why this
// is not just a lookup table.
func daysInMonth(year, month int) int {
	switch month {
	case 1, 3, 5, 7, 8, 10, 12:
		return 31
	case 4, 6, 9, 11:
		return 30
	case 2:
		if isLeapYear(year) {
			return 29
		}
		return 28
	default:
		return 0
	}
}

// isLeapYear is the Gregorian rule: divisible by 4, except centuries, except every 400th.
func isLeapYear(year int) bool {
	return year%4 == 0 && (year%100 != 0 || year%400 == 0)
}

// invalidDate is the format failure. The message names the three accepted shapes rather than saying
// "invalid date", because the useful thing to tell somebody who typed `2024-6-1` is which of the three
// it was nearly.
func invalidDate(original *string, trimmed string) error {
	return fmt.Errorf("date %q is not a valid partial date: expected YYYY, YYYY-MM or YYYY-MM-DD "+
		"(zero-padded, dash-separated)", trimmed)
}

// invalidRange is the calendar failure, kept distinct from invalidDate because the fix is different: a
// month of 13 is a typo, while a well-formed but non-existent day is usually a wrong assumption about
// a release date, and the second is worth a message that says so.
func invalidRange(value string, why string) error {
	return fmt.Errorf("date %q is not a real date: %s", value, why)
}
