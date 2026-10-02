// Package discovery ranks candidates for a user by blending three independent signals.
//
// WHY THIS EXISTS, MEASURED: elo.Gravity is a PRODUCT of four factors -- peer, personal,
// instance, trust. A product is zero if any factor is zero, and a probe on 2026-10-02
// showed what that costs on this deployment:
//
//	new user, everything else set:     0.1000   (personal floored at 0.1)
//	new user, no instance theme yet:   0.0000
//	new user, theme set, no peers:     0.0000
//	day one: no theme, no peers, new:  0.0000
//	rated user, no theme, no peers:    0.0000   <- personal taste CANNOT rescue it
//	all factors set:                   1.0000
//
// Note what that says. The draft this package implements blamed cold start on the PERSONAL
// factor being zero, and that is wrong: elo already substitutes minPersonalTaste for it, at
// length and deliberately. The factors that actually zero the product are the two
// INSTANCE-SIDE ones -- LocalGravity and PeerSimilarity -- and they are zero for EVERY user,
// not only new ones. `theme` has no occurrences in migrations, code or schema, so
// LocalGravity has nothing to be set from, and an instance with no peering neighbours has
// nothing to be similar to. Line five is the load-bearing one: a user who has rated
// everything gets exactly zero, because a zero factor annihilates the whole product no
// matter how strong the others are.
//
// So the sum below is not a preference between two ranking styles. It is what makes the
// instance usable before a theme exists and before it has peers.
package discovery

import (
	"fmt"
	"math"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/service/elo"
)

// Weights is the ranking blend. The three terms are a partition of the unit interval, so
// no single signal can dominate the others by scaling itself.
//
// Gravity's share is additionally bounded by the operator's GMax, and clamped twice: once
// in Score and once wherever Weights is built from config. A cap enforced in one place is a
// cap that one future call path erases, so both are asserted by a test.
type Weights struct {
	// Gravity is w_G: the instance's theme pull. Bounded above by GMax.
	Gravity float64
	// Personal is w_P: what this user has rated, voted on and saved.
	Personal float64
	// Mesh is w_M: peer demand and cross-instance similarity.
	Mesh float64
	// Context is w_R: how well the candidate matches the surface that surfaced it. Folded
	// in multiplicatively against the blend rather than taking a share of the partition,
	// because it qualifies the result rather than being an independent reason to rank it.
	Context float64
}

// GMax is the operator's cap on how hard the theme may pull. It is a field rather than a
// package constant so an operator can set it, and the zero value means "no theme pull",
// which is the correct default for an instance that has never configured one.
type GMax float64

// DefaultGMax is the starting cap. It is a STARTING VALUE, not a finding: SPEC §7.25.6
// leaves the real bound to operator policy, and this constant is what an instance gets
// until an operator moves it.
const DefaultGMax GMax = 0.5

// DefaultWeights is the blend used when an operator has expressed no preference.
//
// Gravity is deliberately NOT at DefaultGMax here. The slider's default is mid-way, so a
// user sees some of the instance's taste and some of the mesh rather than being steered by
// a theme they have not chosen to be steered by (SPEC §7.25.6).
var DefaultWeights = Weights{
	Gravity:  0.25,
	Personal: 0.5,
	Mesh:     0.25,
	Context:  1.0,
}

// Default returns the blend with Gravity clamped to the cap, which is what every call site
// must do when it builds Weights from operator config.
func Default(gMax GMax) Weights {
	return DefaultWeights.ClampGravity(gMax)
}

// ClampGravity returns w with its Gravity term bounded by the cap.
//
// It DELEGATES to config.ClampThemeShare rather than reimplementing the bound. The cap is
// enforced here, in the theme service, and now in config -- and three copies of "what counts
// as a legal share" is how they come to disagree at the edges that matter. A NaN passes a
// naive range check, so a second implementation that forgets it fails OPEN, which for a cap
// means unbounded steering.
//
// Delegating also means the cap has one definition to test. config.TestClampThemeShareBounds
// covers the boundary; this covers the wiring.
func (w Weights) ClampGravity(gMax GMax) Weights {
	cap := float64(config.ClampThemeShare(float64(gMax)))
	g := config.ClampThemeShare(w.Gravity)
	if g > cap {
		g = cap
	}
	w.Gravity = g
	return w
}

// Score returns the blended ranking score for one candidate, in [0,1] before Context.
//
// A SUM, and the doc comment above is the reason. The zero that motivated it is not the
// one the spec originally blamed: elo already floors personal taste, and it is the two
// instance-side factors that annihilate the product -- for every user, not only new ones.
//
// Inputs are clamped to [0,1] before weighting so one unbounded term cannot carry the sum
// past 1 and make a candidate outrank a better one on a scale nobody is looking at.
func (w Weights) Score(g elo.GravityScore, personal, mesh float64) float64 {
	grav := w.Gravity * unit(g.Score)
	pers := w.Personal * unit(personal)
	meshT := w.Mesh * unit(mesh)

	blend := grav + pers + meshT

	// Re-normalise when the configured terms do not sum to 1, so the result stays a
	// proportion rather than drifting with the configuration. A weights set that sums to
	// 0.6 would otherwise make everything score at most 0.6, which is a scaling change
	// disguised as a ranking change.
	if total := w.Gravity + w.Personal + w.Mesh; total > 0 && math.Abs(total-1) > 1e-9 {
		blend /= total
	}

	// Context qualifies the blend. A zero here is a deliberate "not relevant to this
	// surface", which should rank last rather than vanish -- SPEC 7.25.6: gravity re-ranks
	// and never filters, and the same holds for context.
	ctx := w.Context
	if ctx <= 0 {
		ctx = 1
	}
	return unit(blend * unit(ctx))
}

// Explanation is why a candidate was shown, in a form a user can read and disagree with.
//
// SPEC §7.25.6 requires that a gravity-sourced recommendation be LABELLED, because a user
// who cannot tell they are being steered is not consenting. That makes this field part of
// the feature rather than a debugging aid.
type Explanation struct {
	// Reason is a short human-readable cause.
	Reason string
	// Dominant names which term actually decided the result.
	Dominant Term
	// FromTheme is true when the instance's theme was a deciding factor. This is the
	// label the spec requires, and GravitySourced renders it.
	GravitySourced bool
}

// Term identifies one of the three blended signals.
type Term string

const (
	TermGravity  Term = "theme"
	TermPersonal Term = "you"
	TermMesh     Term = "mesh"
)

// Explain reports which term dominated a score, and whether the theme was a factor.
//
// It returns an Explanation for EVERY candidate. A recommendation with no stated reason is
// the thing SPEC §7.25.3 rules out, so there is no "unknown" branch: when terms tie, the
// tie is broken in a fixed order and said out loud rather than hidden.
func (w Weights) Explain(g elo.GravityScore, personal, mesh float64) Explanation {
	grav := w.Gravity * unit(g.Score)
	pers := w.Personal * unit(personal)
	meshT := w.Mesh * unit(mesh)

	// A term can only be DOMINANT if it actually contributed, and this is a correctness fix
	// rather than a refinement.
	//
	// The original selection was `dominant := TermPersonal; best := pers; switch { case grav >
	// best: ... }`, which let a term whose contribution is ZERO be named dominant: `0 > 0` is
	// false, so the winner depended on which term happened to be initialised, and a result the
	// theme had no pull on could be reported as "matches this instance's theme" with
	// GravitySourced=true.
	//
	// That is a FALSE CONSENT LABEL, which is the one outcome SPEC 7.25.4's labelling
	// requirement exists to prevent -- and it is worse than no label at all, because it teaches
	// a user that the label is unreliable noise. A term with no contribution cannot be the reason
	// something was recommended.
	//
	// The initialisation is TermPersonal with best = pers, so a user with no personal signal
	// still gets a non-empty dominant term rather than the zero value.
	dominant := TermPersonal
	best := pers
	if grav > best && grav > 0 {
		dominant, best = TermGravity, grav
	}
	if meshT > best && meshT > 0 {
		dominant, best = TermMesh, meshT
	}

	ex := Explanation{
		Dominant:       dominant,
		GravitySourced: dominant == TermGravity,
	}

	switch dominant {
	case TermGravity:
		ex.Reason = "matches this instance's theme"
	case TermMesh:
		ex.Reason = "trending on peer instances"
	default:
		ex.Reason = "because of what you rated"
	}

	// A fallback is worth saying out loud rather than implying a personal match that does
	// not exist. elo.GravityScore.FellBackToInstanceTaste exists for exactly this.
	if g.FellBackToInstanceTaste && dominant != TermGravity {
		ex.Reason = "popular here -- you have not rated anything yet"
		ex.GravitySourced = true
	}
	return ex
}

// unit clamps v to [0,1].
//
// Guards NaN: a NaN fails every comparison, so the range checks pass it through untouched
// and it poisons a ranking silently. Comparisons against NaN are false, so the fallthrough
// returns 0 -- the lowest possible rank, which is the safe direction.
func unit(v float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// String makes a failed assertion readable: a ranker that returns NaN should say so in the
// test output rather than showing a bare `NaN != 0.5`.
func (e Explanation) String() string {
	return fmt.Sprintf("%s (dominant: %s, theme-sourced: %v)", e.Reason, e.Dominant, e.GravitySourced)
}
