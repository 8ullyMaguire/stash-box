package discovery

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/service/elo"
)

// The cold start, measured against the product it replaces.
//
// This is the gate that fails if someone reverts Score to a product. The probe that
// motivated the package, run 2026-10-02:
//
//	rated user, no theme, no peers:  0.0000
//
// A user who has rated everything scores exactly zero under the product, because
// LocalGravity and PeerSimilarity are zero for every user on an instance with no theme
// object and no peering neighbours -- and `theme` has zero occurrences in migrations, code
// and schema. elo already floors PERSONAL taste at 0.1; the factors that annihilate the
// product are the two instance-side ones.
func TestAColdStartUserStillGetsRankedResults(t *testing.T) {
	w := Default(DefaultGMax)

	// The exact case that measured zero: no theme, no peers, no personal signal, and a
	// user who has rated as much as the type allows.
	g := elo.GravityScore{Score: 0}
	score := w.Score(g, 1.0, 1.0)

	assert.Greater(t, score, 0.0,
		"a user must receive a non-zero score even when every product factor is zero; "+
			"the product measured 0.0000 for this case")
	assert.LessOrEqual(t, score, 1.0, "a score must stay a proportion, not a raw sum")
}

// The cap, enforced in two places, because one place is a place one future caller forgets.
func TestGravityShareCannotExceedTheOperatorCap(t *testing.T) {
	const cap = GMax(0.3)

	// Path 1: ClampGravity bounds the term at build time...
	w := Weights{Gravity: 5.0, Personal: 0.5, Mesh: 0.5, Context: 1.0}.ClampGravity(cap)
	assert.LessOrEqual(t, w.Gravity, 0.3,
		"ClampGravity must bound the gravity term even when configured far above the cap")

	// ...and path 2: Default builds the same clamp, which is what a resolver reading
	// operator config will call.
	assert.LessOrEqual(t, Default(cap).Gravity, 0.3)

	// And the effective weight at maximum gravity is the capped share -- not the
	// configured 5.0 leaking through the blend.
	eff := w.Score(elo.GravityScore{Score: 1.0}, 0, 0)
	assert.LessOrEqual(t, eff, 0.3+1e-9,
		"the effective gravity contribution must respect the cap, got %v", eff)

	// A delegated theme change arrives through the same constructor, so assert the
	// property there rather than on a service path that does not exist yet.
	assert.LessOrEqual(t, Weights{Gravity: 100}.ClampGravity(cap).Gravity, 0.3,
		"a delegated change arriving as a huge configured weight is still bounded")
}

// Gravity RE-RANKS and never FILTERS. A hidden entity is not a de-ranked one.
//
// Both assertions below came from getting the arithmetic wrong first. The first version of
// the "off-theme" case supplied personal=0.2 and mesh=0.2 and then asserted a score of
// exactly 0, which was wrong: with Default weights that is 0.25*0 + 0.5*0.2 + 0.25*0.2 =
// 0.15, and the code was right. A truly off-theme candidate -- no affinity and no other
// signal at all -- is the one that scores zero, and that is the case worth pinning.
func TestAnOffThemeEntityIsNeverRemoved(t *testing.T) {
	w := Default(DefaultGMax)

	// Maximum gravity failure: no theme affinity and no other signal whatsoever.
	bare := w.Score(elo.GravityScore{Score: 0}, 0, 0)

	assert.Equal(t, 0.0, bare,
		"an entity with neither theme affinity nor any other signal scores zero")
	assert.GreaterOrEqual(t, bare, 0.0,
		"a score is a value, not a removal: the caller still receives the candidate")

	// Off-theme but personally interesting: de-ranked, and the number is the reason it is
	// still in the list rather than being an assertion that it is.
	offTheme := w.Score(elo.GravityScore{Score: 0}, 0.2, 0.2)
	assert.InDelta(t, 0.15, offTheme, 1e-9,
		"off-theme with weak other signals scores exactly its non-gravity share")
	assert.Greater(t, offTheme, bare,
		"de-ranking must preserve ordering, or it is filtering with extra steps")

	// The theme cannot push a candidate above a perfect personal match on its own.
	themeOnly := w.Score(elo.GravityScore{Score: 1.0}, 0, 0)
	personalOnly := w.Score(elo.GravityScore{Score: 0}, 1.0, 0)
	assert.Less(t, themeOnly, personalOnly,
		"gravity re-ranks; it does not override a strong personal signal")
}

// Every result carries a reason, and a theme-driven one says so.
func TestTheExplanationNamesTheDominantFactor(t *testing.T) {
	w := Default(DefaultGMax)

	cases := []struct {
		name      string
		g         elo.GravityScore
		personal  float64
		mesh      float64
		wantTerm  Term
		wantTheme bool
	}{
		{
			name:      "theme dominates",
			g:         elo.GravityScore{Score: 1.0},
			personal:  0.0,
			mesh:      0.0,
			wantTerm:  TermGravity,
			wantTheme: true,
		},
		{
			name:      "personal dominates",
			g:         elo.GravityScore{Score: 0.1},
			personal:  1.0,
			mesh:      0.1,
			wantTerm:  TermPersonal,
			wantTheme: false,
		},
		{
			name:      "mesh dominates",
			g:         elo.GravityScore{Score: 0.1},
			personal:  0.1,
			mesh:      1.0,
			wantTerm:  TermMesh,
			wantTheme: false,
		},
		// A fallback where the theme genuinely dominates is still a theme result, and
		// saying "you rated" would be the lie SPEC 7.25.3 rules out.
		{
			name:      "fallback with the theme dominating",
			g:         elo.GravityScore{Score: 1.0, FellBackToInstanceTaste: true},
			personal:  0.1,
			mesh:      0.1,
			wantTerm:  TermGravity,
			wantTheme: true,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ex := w.Explain(c.g, c.personal, c.mesh)
			assert.Equal(t, c.wantTerm, ex.Dominant)
			assert.Equal(t, c.wantTheme, ex.GravitySourced)
			assert.NotEmpty(t, ex.Reason,
				"a recommendation with no stated reason is the thing SPEC 7.25.3 rules out")
			if c.wantTheme {
				assert.Contains(t, ex.Reason, "theme",
					"a theme-sourced result must SAY it is theme-sourced")
			}
		})
	}
}

// The fallback wording, which is the case the first version of this test got wrong: it
// asserted a fallback message while the theme term legitimately dominated, so the fallback
// branch did not fire and the assertion failed. 0.5 gravity against 0.2 personal and 0.1
// mesh is the case where personal would otherwise be named -- which is exactly when the
// floor must be disclosed.
func TestAFallbackIsNotPresentedAsAPersonalMatch(t *testing.T) {
	w := Default(DefaultGMax)

	// Personal wins the blend, but only because of the 0.1 floor standing in for a user
	// with no ratings at all. These inputs were SOLVED rather than guessed: with the
	// default weights the personal term is 0.5*p and each other term 0.25*x, so personal
	// can only win on a weak signal when g and m both sit just above 0.2*p. At
	// g=0.45, p=0.25, m=0.45 that is grav 0.1125, pers 0.1250, mesh 0.1125 -- personal
	// wins by a hair, on a signal that is not really the user's.
	ex := w.Explain(elo.GravityScore{Score: 0.45, FellBackToInstanceTaste: true}, 0.25, 0.45)

	assert.Equal(t, TermPersonal, ex.Dominant,
		"these inputs must reach the personal-dominant branch, or this test proves nothing")
	assert.Contains(t, ex.Reason, "not rated",
		"a fallback must not be presented as a personal match")
	assert.True(t, ex.GravitySourced, "a fallback IS theme-sourced and must be labelled so")

	// And the contrast, asserted in both directions. Earlier drafts of this test used
	// g=0.5, p=0.2, m=0.1 -- where the theme dominates and "matches this instance's theme"
	// is already honest, so the disclosure branch is correctly skipped and asserting it
	// failed. Asserting the contrast is what stops "fixing" this by always disclosing.
	themeWins := w.Explain(elo.GravityScore{Score: 0.9, FellBackToInstanceTaste: true}, 0.1, 0.1)
	assert.Equal(t, TermGravity, themeWins.Dominant)
	assert.Contains(t, themeWins.Reason, "theme")
	assert.NotContains(t, themeWins.Reason, "not rated",
		"when the theme is the real reason, the floor disclosure is noise")
}

// A NaN anywhere must not silently poison a ranking.
func TestANonFiniteInputCannotProduceANonFiniteScore(t *testing.T) {
	w := Default(DefaultGMax)
	nan := math.NaN()
	inf := math.Inf(1)

	for name, in := range map[string]struct{ g, p, m float64 }{
		"NaN gravity":       {g: nan, p: 1, m: 1},
		"NaN personal":      {g: 1, p: nan, m: 1},
		"NaN mesh":          {g: 1, p: 1, m: nan},
		"Inf gravity":       {g: inf, p: 1, m: 1},
		"negative personal": {g: 1, p: -5, m: 1},
		"all NaN":           {g: nan, p: nan, m: nan},
	} {
		t.Run(name, func(t *testing.T) {
			s := w.Score(elo.GravityScore{Score: in.g}, in.p, in.m)
			require.False(t, math.IsNaN(s), "score must never be NaN (input %v)", in)
			require.False(t, math.IsInf(s, 0), "score must never be infinite (input %v)", in)
			assert.GreaterOrEqual(t, s, 0.0)
			assert.LessOrEqual(t, s, 1.0)
		})
	}
}

// A weights set that does not sum to 1 must not silently rescale every ranking.
func TestWeightsThatDoNotSumToOneStayAProportion(t *testing.T) {
	half := Weights{Gravity: 0.125, Personal: 0.25, Mesh: 0.125, Context: 1}
	full := Weights{Gravity: 0.25, Personal: 0.5, Mesh: 0.25, Context: 1}

	sHalf := half.Score(elo.GravityScore{Score: 1}, 1, 1)
	sFull := full.Score(elo.GravityScore{Score: 1}, 1, 1)

	assert.InDelta(t, sFull, sHalf, 1e-9,
		"re-normalising keeps the ORDER; without it a mis-scaled config is a ranking change")
}

// The slider's default must not sit at the cap. SPEC 7.25.6: mid-way, so a user is not
// steered by a theme they did not choose.
func TestTheDefaultBlendSitsBelowTheCap(t *testing.T) {
	w := Default(DefaultGMax)
	assert.Less(t, w.Gravity, float64(DefaultGMax),
		"the default gravity share must be below the cap, not at it")
	assert.Equal(t, 1.0, w.Gravity+w.Personal+w.Mesh,
		"the three terms must partition the unit interval so no term dominates by scaling")
}
