package config

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
)

// THE CAP'S SINGLE DEFINITION, AT ITS BOUNDARIES.
//
// SPEC 7.25.6 requires the operator's cap to hold through every path -- including a
// delegated theme change. That makes this the function the whole guarantee rests on, and the
// boundary cases are where a cap fails OPEN rather than closed.
//
// This package has no test file at all, which is why this is the first. The NaN case in
// particular is the one a reimplementation forgets: NaN fails EVERY comparison, so
// `if v < 0 { return 0 }; if v > 1 { return 1 }; return v` returns NaN unchanged.

func TestClampThemeShareBounds(t *testing.T) {
	cases := []struct {
		name string
		in   float64
		want float64
	}{
		{"mid range", 0.42, 0.42},
		{"exactly zero", 0, 0},
		{"exactly one", 1, 1},
		{"just below zero", -0.0001, 0},
		{"just above one", 1.0001, 1},
		{"far below", -99, 0},
		{"far above", 99, 1},

		// The case that matters. NaN is not "out of range", it is a value that cannot be
		// ordered at all, and a naive two-sided clamp passes it through untouched. It then
		// propagates into a ranking, where every comparison against it is false, so the
		// poisoned term silently wins or silently vanishes depending on what it is
		// multiplied by. Failing closed to 0 -- no pull -- is the only safe direction.
		{"NaN fails closed", math.NaN(), 0},

		// Infinities are the same failure with a sign. An +Inf cap would be an unbounded
		// pull, so it clamps to the maximum legal share rather than being passed through.
		{"positive infinity", math.Inf(1), 1},
		{"negative infinity", math.Inf(-1), 0},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ClampThemeShare(c.in)

			// Assert on both the value AND finiteness, because a NaN result compares
			// false against every expected value and would make an equality assertion fail
			// confusingly rather than clearly.
			requireFinite(t, got, c.in)
			assert.InDelta(t, c.want, got, 1e-12,
				"ClampThemeShare(%v) must be %v", c.in, c.want)
		})
	}
}

// SPEC 7.25.6: "the slider's default sits mid-way, not at the cap."
//
// This is a consent property, not a tuning preference. A default AT the cap would make every
// new user's feed the instance's taste before they have seen the control that changes it, and
// a user who cannot tell they are being steered is not consenting (the same reasoning as the
// labelling requirement one section earlier).
func TestTheThemeSliderDefaultSitsBelowTheCap(t *testing.T) {
	assert.Less(t, DefaultThemeDefault, DefaultThemeGMax,
		"the resting position must be strictly below the cap")

	// And strictly above zero, because a default of 0 is the opposite failure: an instance
	// with a theme that never influences anything has not implemented the pull at all.
	assert.Greater(t, DefaultThemeDefault, 0.0,
		"the default must leave the instance's theme some pull, or the feature is inert")

	// Mid-way is the spec's wording; assert the band rather than an exact number so an
	// operator can retune without breaking the test.
	midpoint := DefaultThemeGMax / 2
	assert.InDelta(t, midpoint, DefaultThemeDefault, DefaultThemeGMax/4,
		"the default should sit near the midpoint between personal and theme")
}

// The accessors must be safe against a config file that says something illegal, because a
// config value is operator input and the repo's existing convention (see
// ClampEditUpdateMinTrustLevel) is that it fails closed rather than open.
func TestTheThemeAccessorsClampIllegalConfiguredValues(t *testing.T) {
	originalMax, originalDefault := C.ThemeGMax, C.ThemeDefault
	t.Cleanup(func() {
		C.ThemeGMax, C.ThemeDefault = originalMax, originalDefault
	})

	cases := []struct {
		name     string
		max      float64
		fallback float64
		wantMax  float64
	}{
		{"negative cap", -1, -1, 0},
		{"absurd cap", 50, 50, 1},
		{"NaN cap", math.NaN(), math.NaN(), 0},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			C.ThemeGMax, C.ThemeDefault = c.max, c.fallback
			got := GetThemeGMax()
			requireFinite(t, got, c.max)
			assert.InDelta(t, c.wantMax, got, 1e-12,
				"an operator config naming an illegal cap must clamp, not pass through")

			// The same for the slider default.
			gotDefault := GetThemeDefault()
			requireFinite(t, gotDefault, c.fallback)
			assert.GreaterOrEqual(t, gotDefault, 0.0)
			assert.LessOrEqual(t, gotDefault, 1.0)
		})
	}
}

// requireFinite fails with a clear message rather than letting a NaN propagate into an
// InDelta assertion, where the failure message would be "expected 0, got NaN" and the cause
// would be invisible.
func requireFinite(t *testing.T, got, input float64) {
	t.Helper()
	if math.IsNaN(got) {
		t.Fatalf("ClampThemeShare(%v) returned NaN; a NaN result passes every downstream "+
			"comparison and poisons a ranking silently", input)
	}
	if math.IsInf(got, 0) {
		t.Fatalf("ClampThemeShare(%v) returned an infinity; the cap must always be finite", input)
	}
}
