package scene

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/stashapp/stash-box/internal/config"
)

// `require_scene_date` decides whether a scene must carry a date.
//
// THE PROPERTY, STATED IN BOTH DIRECTIONS. Not "an undated scene is accepted" — that is only half the
// contract, and a guard wired so that it always refuses passes it. Which of the two behaviours applies is
// the OPERATOR'S CHOICE, and both settings have to behave as configured.

func withSceneDateRequired(t *testing.T, required bool) {
	t.Helper()
	original := config.C.RequireSceneDate
	config.C.RequireSceneDate = required
	t.Cleanup(func() { config.C.RequireSceneDate = original })
}

// BUILDS THE POINTERS SceneCreateInput's optional fields need: `title`, `details` and `date` are all
// nullable in the schema, so gqlgen generates `*string` for each.
//
// NAMED datePtr, NOT date: a helper called `date` collides with the `Date` field it is being assigned
// to inside the struct literal, which does not compile and reads as a type error rather than a naming
// one.
func datePtr(s string) *string { return &s }

// THE GUARD IS CALLED DIRECTLY, NOT THROUGH Create.
//
// The first version called `(&Scene{}).Create(...)`, which PANICKED at `s.withTxn` — a zero-value Scene has
// no queries. The guard sits above that line so it did run; the panic was simply the next thing needing a
// database. Reaching it would have made this a test that only passes where a pool exists, in a package whose
// integration suite is a separate build. The integration suite proves the guard is WIRED to Create; this
// proves what it DECIDES.

// WITH the flag on (the DEFAULT): a blank date is refused, and the error names the flag so an admin knows
// what to change.
func TestASceneWithoutADateIsRefusedWhenTheFlagRequiresOne(t *testing.T) {
	withSceneDateRequired(t, true)

	err := CheckSceneDateRequired(datePtr(""))

	assert.ErrorIs(t, err, ErrSceneDateRequired,
		"with require_scene_date on, a blank date must be refused")

	assert.Contains(t, err.Error(), "require_scene_date",
		"the error must NAME the flag: the refusal is an operator's policy, and a caller who cannot see "+
			"which setting causes it has no way to act on it")
}

// WITH the flag off: a blank date is accepted, which is the whole point of the setting.
func TestASceneWithoutADateIsAcceptedWhenTheFlagAllowsIt(t *testing.T) {
	withSceneDateRequired(t, false)

	assert.NoError(t, CheckSceneDateRequired(datePtr("")),
		"with require_scene_date off a blank date must NOT be refused — that is the setting's entire purpose")
}

// NIL IS ABSENT TOO. A client may express "no date" by omitting the field or by sending "", and a rule that
// depended on which one it chose would be a rule nobody could satisfy reliably.
func TestANilDateCountsAsAbsent(t *testing.T) {
	withSceneDateRequired(t, true)

	assert.ErrorIs(t, CheckSceneDateRequired(nil), ErrSceneDateRequired,
		"an omitted date is an absent date; gqlgen generates a *string precisely so the two can differ")
}

// A WHITESPACE-only date is absent, not a date. `String!` would have accepted it, which is the whole reason
// the check trims rather than comparing to "".
func TestAWhitespaceOnlyDateCountsAsAbsent(t *testing.T) {
	withSceneDateRequired(t, true)

	assert.ErrorIs(t, CheckSceneDateRequired(datePtr("   ")), ErrSceneDateRequired,
		"a padded field is not a date, and the flag requires one")
}

// A PARTIAL DATE IS A DATE. `2024` and `2024-07` satisfy the requirement — this is what the partial-date
// support (#14) is for, and refusing it would contradict that work.
func TestAPartialDateSatisfiesTheRequirement(t *testing.T) {
	withSceneDateRequired(t, true)

	for _, partial := range []string{"2024", "2024-07", "2024-07-31"} {
		assert.NoError(t, CheckSceneDateRequired(datePtr(partial)),
			"%q is a date, so it must satisfy a requirement for a date", partial)
	}
}

// NOT A FORMAT CHECK. A MALFORMED date is ParsePartialDate's business (#14). Conflating the two would turn a
// typo into a policy error and send the caller looking in the wrong place.
func TestTheCreateGuardDoesNotValidateTheDateFormat(t *testing.T) {
	withSceneDateRequired(t, true)

	assert.NoError(t, CheckSceneDateRequired(datePtr("not-a-date")),
		"format validation belongs to ParsePartialDate; if this guard also rejected it, a typo would be "+
			"reported as a policy violation and the caller would go looking in the wrong place")
}
