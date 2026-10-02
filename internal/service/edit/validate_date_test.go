package edit

// The partial-date validator, as reached from the edit path (SPEC §7.26 phase B).
//
// These are in-package (`package edit`, not `edit_test`) because `validateSceneEditInput` is
// unexported and this needs to call it directly. That is a deliberate trade: reaching it through the
// full mutation would need a pending edit, a scene, and a draft, and the property under test is a
// pure function of the input -- whether a malformed date is refused BEFORE it is stored. Driving it
// directly tests that, and the mutation gate below proves the call site is load-bearing rather than
// dead code.
//
// THE PROPERTY. `scenes.date` is TEXT, so before this a malformed date was accepted, stored, and then
// compared as a STRING by the pre-submit duplicate check -- which means it matched nothing, ever. The
// author got no duplicate warning on a scene whose date they mistyped and had no way to find out why.
// A validator nothing calls would leave that exactly as broken, so the point of these tests is that
// they FAIL when the calls are removed.

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/models"
)

func datePtr(s string) *string { return &s }

// aPendingEdit is the minimum `validateSceneEditInput` needs. Its ID is the nil UUID rather than a
// string because `models.Edit.ID` is a `uuid.UUID` -- I read the signature rather than assuming, which
// is the same lesson as the `ReleaseDate` field that does not exist on this input.
//
// PENDING matters: `validateEditPrerequisites` refuses a non-pending edit before the input is looked
// at, so a REJECTED edit would short-circuit every assertion here into passing for the wrong reason.
// The status goes through `VoteStatusEnum.String()`, which is how `validateEditPrerequisites` reads it
// back, rather than a hand-written "PENDING" that could drift from the enum.
func aPendingEdit() *models.Edit {
	return &models.Edit{ID: uuid.Nil, Status: models.VoteStatusEnumPending.String()}
}

// The malformed dates that must be refused. Chosen to cover the two failure classes separately: a
// bad SHAPE, and a well-shaped value that is not a real calendar date.
var rejectedDates = []struct {
	in  string
	why string
}{
	{"2024-6-1", "not zero-padded -- would silently never match a stored 2024-06-01"},
	{"2024/06/01", "slash separator"},
	{"garbage", "not a date at all"},
	{"2024-13-01", "month 13 -- a regex would accept this"},
	{"2024-02-31", "February 31st -- a regex would accept this too"},
	{"2023-02-29", "not a leap year"},
}

// A malformed date on an edit is REFUSED, and the error is the date sentinel so a client can tell a
// bad date from a bad studio id.
func TestAMalformedSceneEditDateIsRefused(t *testing.T) {
	ctx := context.Background()

	for _, c := range rejectedDates {
		input := models.SceneEditInput{
			Details: &models.SceneEditDetailsInput{Date: datePtr(c.in)},
		}

		err := validateSceneEditInput(ctx, nil, input, aPendingEdit(), true)
		require.Error(t, err, "%q (%s) must be refused", c.in, c.why)
		assert.ErrorIs(t, err, ErrInvalidDate,
			"%q must be reported as a date problem, so a client does not read it as a bad studio or tag", c.in)
		assert.Contains(t, err.Error(), c.in,
			"the error must name the offending value, or the author cannot tell which field is wrong")
	}
}

// PRODUCTION DATE GETS THE SAME TREATMENT. Validating `date` and not `production_date` is precisely the
// "inconsistent validation" the item exists to remove: both are TEXT columns in the same partial
// format, and both are compared as strings by the duplicate check's route.
func TestAMalformedProductionDateIsRefused(t *testing.T) {
	ctx := context.Background()

	for _, c := range rejectedDates {
		input := models.SceneEditInput{
			Details: &models.SceneEditDetailsInput{ProductionDate: datePtr(c.in)},
		}

		err := validateSceneEditInput(ctx, nil, input, aPendingEdit(), true)
		require.Error(t, err, "production_date %q (%s) must be refused too", c.in, c.why)
		assert.ErrorIs(t, err, ErrInvalidDate)
	}
}

// EVERY VALID PRECISION PASSES, and gets past the date check. This is the half that would break if the
// validator were too strict: migration 42 exists to store partial dates, so rejecting `2024` or
// `2024-06` would refuse the exact input the schema was built for.
//
// The check is that the error is NOT ErrInvalidDate -- a later validation may still fire, and this
// test is about the date gate specifically rather than about the whole function succeeding. `queries`
// is nil, so a studio or performer lookup would panic if one were attempted, which is also the point:
// with no ids supplied, the date is the only field under test.
func TestEveryValidPrecisionPassesTheDateCheck(t *testing.T) {
	ctx := context.Background()
	valid := []string{"2024", "2024-06", "2024-06-01", "2024-02-29", "0001", "9999-12-31"}

	for _, v := range valid {
		for field, input := range map[string]models.SceneEditInput{
			"date":            {Details: &models.SceneEditDetailsInput{Date: datePtr(v)}},
			"production_date": {Details: &models.SceneEditDetailsInput{ProductionDate: datePtr(v)}},
		} {
			err := validateSceneEditInput(ctx, nil, input, aPendingEdit(), true)
			if err != nil {
				assert.NotErrorIs(t, err, ErrInvalidDate,
					"%s=%q is a valid partial date and must pass the date gate (got: %v)", field, v, err)
			}
		}
	}
}

// AN ABSENT DATE IS NOT AN ERROR, for the same reason it is not one in the parser: a blank form field
// means "no date", and `Date: nil` is how a client says exactly that. Making it an error would make
// it impossible to create an edit that touches only a title.
func TestAnAbsentDatePasses(t *testing.T) {
	ctx := context.Background()
	input := models.SceneEditInput{
		Details: &models.SceneEditDetailsInput{Title: datePtr("A title, no date at all")},
	}

	err := validateSceneEditInput(ctx, nil, input, aPendingEdit(), true)
	if err != nil {
		assert.NotErrorIs(t, err, ErrInvalidDate,
			"an absent date is not an invalid one (got: %v)", err)
	}
}

// A WHITESPACE-PADDED date is accepted, because the parser trims rather than refusing. A form field
// arrives padded, and a refusal that does not say which character is wrong is worse than storing the
// date the author clearly meant. This asserts the trim survives the trip through the edit path, so a
// future change to the parser does not quietly make the API reject padded input.
func TestAPaddedDateIsAccepted(t *testing.T) {
	ctx := context.Background()
	input := models.SceneEditInput{
		Details: &models.SceneEditDetailsInput{Date: datePtr("  2024-06-01  ")},
	}

	err := validateSceneEditInput(ctx, nil, input, aPendingEdit(), true)
	if err != nil {
		assert.NotErrorIs(t, err, ErrInvalidDate,
			"a padded date is trimmed by the parser, not refused (got: %v)", err)
	}
}

// AN EDIT WITH NO DETAILS IS NOT AN EDIT TO VALIDATE, and the early return must stay ahead of the date
// check rather than after it. A destroy operation carries no details, and a nil dereference there
// would take out every destroy.
func TestAnEditWithNoDetailsIsUntouched(t *testing.T) {
	ctx := context.Background()
	input := models.SceneEditInput{Details: nil}

	err := validateSceneEditInput(ctx, nil, input, aPendingEdit(), true)
	assert.NoError(t, err, "no details means nothing to validate, including no date")
}
