package theme

import (
	"errors"
	"math"
	"testing"
	"time"
)

// ONE TEST PER GUARD, NAMED AS SPEC 7.25.5 NAMES THEM.
//
// The spec lists seven guards and says each gets a named test. A guard without a test is a
// comment, and the reason this package exists at all is that unbounded power over the theme
// is a closed loop -- vanguards are chosen for agreeing with it.
//
// Every test drives an injected clock rather than sleeping. A rate limit or a timelock
// tested with real time is either slow or skipped, and a skipped guard is not a guard.

// qualifying returns signals that clear all three thresholds, so a test can vary one thing.
func qualifying() Signals {
	return Signals{Resonance: 0.9, Trust: 0.8, ContributionScore: 0.7}
}

// at builds a service with a clock parked at a known instant.
func at(t time.Time) *Service {
	s := New()
	s.Now = func() time.Time { return t }
	return s
}

var epoch = time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC)

// GUARD 1 -- bounded step size.
func TestADelegatedChangeCannotMoveOneAxisFurtherThanMaxStep(t *testing.T) {
	s := at(epoch)
	if _, err := s.Delegate("u1", qualifying(), false); err != nil {
		t.Fatalf("delegate: %v", err)
	}

	// Exactly at the bound is allowed -- an inclusive bound is what makes gradual movement
	// possible at all.
	atBound, err := s.Propose("u1", 2, "at bound", Diff{"tag:a": s.Limits.MaxStep}, false)
	if err != nil {
		t.Fatalf("a change of exactly MaxStep must be allowed: %v", err)
	}
	if atBound.ID == 0 {
		t.Fatal("proposal must be recorded")
	}

	// Beyond it is refused, and refused AT PROPOSAL time rather than at apply time, so an
	// impossible change is never queued.
	_, err = s.Propose("u1", 3, "over bound", Diff{"tag:a": s.Limits.MaxStep + 0.01}, false)
	if !errors.Is(err, ErrStepTooLarge) {
		t.Fatalf("an over-large single-axis change must be refused, got %v", err)
	}

	// And an axis is not a loophole: several small changes are still several changes, and
	// the rate limit is what stops them accumulating. Asserted below in the rate test.
}

// The bound is re-checked at apply time, because a limit that changed between proposal and
// application must not let through something that is no longer legal.
func TestTheStepBoundIsRecheckedAtApplyTime(t *testing.T) {
	s := at(epoch)
	_, _ = s.Delegate("u1", qualifying(), false)
	p, err := s.Propose("u1", 2, "legal now", Diff{"tag:a": 0.05}, false)
	if err != nil {
		t.Fatalf("propose: %v", err)
	}

	// The operator tightens the bound before the timelock expires.
	s.Limits.MaxStep = 0.01
	s.Now = func() time.Time { return epoch.Add(48 * time.Hour) } // past the timelock

	if err := s.Apply(p.ID); !errors.Is(err, ErrStepTooLarge) {
		t.Fatalf("a change legal at proposal time but illegal now must be refused, got %v", err)
	}
}

// GUARD 2 -- rate limit.
func TestDelegatedChangesAreRateLimitedPerWindow(t *testing.T) {
	s := at(epoch)
	_, _ = s.Delegate("u1", qualifying(), false)

	// A rate limit cannot be tested by stepping time forward. It has to be tested by
	// holding time still and trying again.
	//
	// Two versions of this test failed before this one, and neither failure was the guard:
	//
	//   v1 stepped 48h per change and expected the limit at 3. It applied all 5 -- a 48h
	//      step on a 24h window puts every change outside the previous one's window, so
	//      the limit can never fire.
	//   v2 stepped just past the timelock. It applied 1. A probe showed why: Propose
	//      stamps CreatedAt from the SAME clock, so each proposal was created one minute
	//      after the last apply, and its timelock had not elapsed when it was applied.
	//      Every iteration failed with ErrTimelockActive, which the loop read as a limit.
	//      The report of "1" looked exactly like a working guard.
	//
	// The shape that actually exercises a rate limit: propose all N FIRST at a fixed time,
	// then advance past the timelock once and apply them in quick succession, so they all
	// land inside one window.
	proposals := make([]*Proposal, 0, 5)
	for i := 1; i <= 5; i++ {
		p, err := s.Propose("u1", i+1, "change", Diff{"tag:a": 0.01}, false)
		if err != nil {
			t.Fatalf("propose %d: %v", i, err)
		}
		proposals = append(proposals, p)
	}

	// Past the timelock, and only minutes into the rate window.
	s.Now = func() time.Time { return epoch.Add(s.Limits.Timelock + 5*time.Minute) }

	applied := 0
	var lastErr error
	for _, p := range proposals {
		if err := s.Apply(p.ID); err != nil {
			lastErr = err
			break
		}
		// Count it. The rewrite that fixed the timelock interaction dropped this line,
		// and the test reported "0 applied" while the probe showed 3 -- a failing
		// assertion whose message contradicted the code it was testing.
		applied++
		// Nudge forward a minute at a time so each application is a distinct instant,
		// but every one of them stays well inside the 24h window.
		next := s.Now().Add(time.Minute)
		s.Now = func() time.Time { return next }
	}

	if applied != s.Limits.RateLimit {
		t.Fatalf("expected exactly %d applications before the limit, got %d",
			s.Limits.RateLimit, applied)
	}
	if !errors.Is(lastErr, ErrRateLimited) {
		t.Fatalf("the change past the limit must be rate limited, got %v", lastErr)
	}

	// And the window actually rolls: after it passes, another change applies.
	p, _ := s.Propose("u1", 99, "later", Diff{"tag:a": 0.01}, false)
	s.Now = func() time.Time { return epoch.Add(s.Limits.RateWindow + 72*time.Hour) }
	if err := s.Apply(p.ID); err != nil {
		t.Fatalf("the limit must roll off after its window, got %v", err)
	}
}

// GUARD 3 -- timelock and veto.
func TestAProposalIsAppliedOnlyAfterTheTimelockAndNotVetoed(t *testing.T) {
	s := at(epoch)
	_, _ = s.Delegate("u1", qualifying(), false)
	p, err := s.Propose("u1", 2, "change", Diff{"tag:a": 0.05}, false)
	if err != nil {
		t.Fatalf("propose: %v", err)
	}

	// Inside the timelock: refused. This window is the admin's veto window.
	s.Now = func() time.Time { return epoch.Add(s.Limits.Timelock - time.Hour) }
	if err := s.Apply(p.ID); !errors.Is(err, ErrTimelockActive) {
		t.Fatalf("a proposal inside its timelock must not apply, got %v", err)
	}

	// The admin vetoes during that window.
	if err := s.Veto(p.ID, "admin", "this narrows the instance too far"); err != nil {
		t.Fatalf("veto: %v", err)
	}

	// Past the timelock, the veto still holds. A veto is not a race it can lose.
	s.Now = func() time.Time { return epoch.Add(s.Limits.Timelock + time.Hour) }
	if err := s.Apply(p.ID); !errors.Is(err, ErrVetoed) {
		t.Fatalf("a vetoed proposal must never apply, got %v", err)
	}
	if len(s.Theme) != 0 {
		t.Fatal("a vetoed proposal must leave the theme untouched")
	}
}

// A veto with no reason is an unrecorded refusal, so it must be refused.
func TestAVetoRequiresAReason(t *testing.T) {
	s := at(epoch)
	_, _ = s.Delegate("u1", qualifying(), false)
	p, _ := s.Propose("u1", 2, "change", Diff{"tag:a": 0.05}, false)

	if err := s.Veto(p.ID, "admin", "  "); err == nil {
		t.Fatal("a veto with a blank reason must be refused")
	}
	if err := s.Veto(p.ID, "admin", "because"); err != nil {
		t.Fatalf("a veto with a reason must be accepted: %v", err)
	}
}

// GUARD 4 -- seat cap and term limits.
func TestTheDelegatedSeatCapAndTermLimitAreEnforced(t *testing.T) {
	s := at(epoch)

	for i := 0; i < s.Limits.SeatCap; i++ {
		if _, err := s.Delegate(string(rune('a'+i)), qualifying(), false); err != nil {
			t.Fatalf("delegate %d of %d: %v", i+1, s.Limits.SeatCap, err)
		}
	}
	// The next one is over the cap. This is what stops a bloc forming from within.
	_, err := s.Delegate("one-too-many", qualifying(), false)
	if !errors.Is(err, ErrSeatCapReached) {
		t.Fatalf("the seat past the cap must be refused, got %v", err)
	}

	// TERM LIMIT. A grant made once and never revisited must stop working, or a standing
	// bloc forms out of stale delegations.
	s2 := at(epoch)
	if _, err := s2.Delegate("u1", qualifying(), false); err != nil {
		t.Fatalf("delegate: %v", err)
	}
	_, err = s2.Propose("u1", 2, "while valid", Diff{"tag:a": 0.01}, false)
	if err != nil {
		t.Fatalf("a delegate inside their term must be able to propose: %v", err)
	}

	// Past the term, the same user is no longer a delegate.
	s2.Now = func() time.Time { return epoch.Add(s2.Limits.TermLength + time.Hour) }
	_, err = s2.Propose("u1", 3, "after term", Diff{"tag:a": 0.01}, false)
	if !errors.Is(err, ErrTermExpired) {
		t.Fatalf("an expired term must stop the delegation, got %v", err)
	}
}

// GUARD 5 -- independence. The subtle one.
func TestAResonanceBuiltFromBlocVotesDoesNotQualify(t *testing.T) {
	// A candidate with the best numbers available, and one signal excluded.
	s := qualifying()
	s.Resonance = 1.0
	s.Trust = 1.0
	s.ContributionScore = 1.0
	s.BlocVote = true

	err := QualifiesVanguard(s)
	if !errors.Is(err, ErrNotQualifies) {
		t.Fatalf("perfect signals must still not qualify when built from bloc votes, got %v", err)
	}
	// The message has to say WHY, because "does not qualify" on a candidate with three
	// perfect scores is indistinguishable from a bug to whoever is being turned down.
	if err != nil && !contains(err.Error(), "bloc") {
		t.Fatalf("the refusal must name the independence guard, got %q", err)
	}

	// And the same candidate WITHOUT the bloc exclusion qualifies, so the guard is doing
	// the work rather than the thresholds.
	s.BlocVote = false
	if err := QualifiesVanguard(s); err != nil {
		t.Fatalf("the same signals must qualify once the bloc exclusion is lifted: %v", err)
	}
}

// Resonance alone must not qualify anyone: it would describe the existing population
// rather than select from it.
func TestVanguardQualificationNeedsAllThreeSignalsNotOne(t *testing.T) {
	cases := map[string]func(*Signals){
		"low resonance":    func(s *Signals) { s.Resonance = 0.1 },
		"low trust":        func(s *Signals) { s.Trust = 0.1 },
		"low contribution": func(s *Signals) { s.ContributionScore = 0.1 },
	}
	for name, weaken := range cases {
		t.Run(name, func(t *testing.T) {
			s := qualifying()
			weaken(&s)
			if err := QualifiesVanguard(s); !errors.Is(err, ErrNotQualifies) {
				t.Fatalf("a candidate failing only %s must not qualify, got %v", name, err)
			}
		})
	}

	// A NaN must fail closed. A NaN fails every comparison, so a naive threshold check
	// would pass it and qualify someone on a broken input.
	for name, s := range map[string]Signals{
		"NaN resonance": {Resonance: math.NaN(), Trust: 1, ContributionScore: 1},
		"NaN trust":     {Resonance: 1, Trust: math.NaN(), ContributionScore: 1},
		"out of range":  {Resonance: 1.5, Trust: 1, ContributionScore: 1},
	} {
		t.Run(name, func(t *testing.T) {
			if err := QualifiesVanguard(s); !errors.Is(err, ErrNotQualifies) {
				t.Fatalf("a non-usable %s must not qualify, got %v", name, err)
			}
		})
	}
}

// GUARD 6 -- drift report.
func TestTheDriftReportMeasuresDistanceFromTheOriginalVersion(t *testing.T) {
	s := at(epoch)
	_, _ = s.Delegate("u1", qualifying(), false)
	original := Vector{"tag:a": 0.2, "tag:b": 0.1}
	for k, v := range original {
		s.Theme[k] = v
	}

	// No change, no drift.
	if d := s.Drift(original); d != 0 {
		t.Fatalf("an unchanged theme must report zero drift, got %v", d)
	}

	// One maximum step on one axis.
	s.Theme["tag:a"] += s.Limits.MaxStep
	if d := s.Drift(original); math.Abs(d-s.Limits.MaxStep) > 1e-9 {
		t.Fatalf("one step must read as one step of drift, got %v want %v", d, s.Limits.MaxStep)
	}

	// A key ADDED to the theme counts as drift. This is the case an intersection-only
	// implementation would report as zero, which is exactly the case where a vanguard has
	// quietly introduced a new axis to the instance's taste.
	s.Theme["tag:new"] = 0.3
	if d := s.Drift(original); math.Abs(d-(s.Limits.MaxStep+0.3)) > 1e-9 {
		t.Fatalf("an added axis must count as drift, got %v", d)
	}

	// And a key REMOVED (weighted to zero) counts too, symmetrically.
	delete(s.Theme, "tag:new")
	if d := s.Drift(original); math.Abs(d-s.Limits.MaxStep) > 1e-9 {
		t.Fatalf("removing the added axis must return drift to one step, got %v", d)
	}
}

// GUARD 7 -- audit.
func TestEveryThemeProposalApplicationAndVetoIsAudited(t *testing.T) {
	s := at(epoch)
	_, _ = s.Delegate("u1", qualifying(), false)

	p, _ := s.Propose("u1", 2, "change", Diff{"tag:a": 0.05}, false)
	s.Now = func() time.Time { return epoch.Add(48 * time.Hour) }
	_ = s.Apply(p.ID)

	v, _ := s.Propose("u1", 3, "second", Diff{"tag:b": 0.05}, false)
	s.Now = func() time.Time { return epoch.Add(96 * time.Hour) }
	_ = s.Veto(v.ID, "admin", "no")

	seen := map[AuditAction]int{}
	for _, e := range s.Audit {
		seen[e.Action]++
		if e.At.IsZero() {
			t.Fatalf("audit entry %s has no timestamp", e.Action)
		}
	}
	for _, want := range []AuditAction{AuditDelegated, AuditProposed, AuditApplied, AuditVetoed} {
		if seen[want] == 0 {
			t.Fatalf("%s must appear in the trail; recorded: %v", want, seen)
		}
	}

	// The veto's REASON is in the trail, not just the fact of it.
	found := false
	for _, e := range s.Audit {
		if e.Action == AuditVetoed && e.Reason == "no" && e.UserID == "admin" {
			found = true
		}
	}
	if !found {
		t.Fatal("the veto's reason and author must be in the trail")
	}
}

// Delegation is explicit. A user who is not a delegate cannot propose, however strong
// their signals.
func TestOnlyADelegatedUserMayPropose(t *testing.T) {
	s := at(epoch)

	// No delegation at all.
	_, err := s.Propose("stranger", 2, "change", Diff{"tag:a": 0.01}, false)
	if !errors.Is(err, ErrNotDelegated) {
		t.Fatalf("a non-delegate must not propose, got %v", err)
	}

	// Signals alone are not a grant.
	s2 := at(epoch)
	if _, err := s2.Delegate("u1", qualifying(), false); err != nil {
		t.Fatalf("delegate: %v", err)
	}
	s2.Undelegate("u1")
	_, err = s2.Propose("u1", 3, "change", Diff{"tag:a": 0.01}, false)
	if !errors.Is(err, ErrNotDelegated) {
		t.Fatalf("an undelegated user must not propose, got %v", err)
	}
}

// The operator may appoint someone who would not have qualified. SPEC 7.25.5: the default
// is algorithmic "with manual override".
func TestTheOperatorMayOverrideTheQualificationThreshold(t *testing.T) {
	s := at(epoch)
	weak := Signals{Resonance: 0.2, Trust: 0.2, ContributionScore: 0.2}

	if _, err := s.Delegate("weak", weak, false); !errors.Is(err, ErrNotQualifies) {
		t.Fatalf("without the override a weak candidate must not be delegated, got %v", err)
	}
	if _, err := s.Delegate("weak", weak, true); err != nil {
		t.Fatalf("with the override the operator may appoint anyone, got %v", err)
	}
}

// contains is a substring check, kept local so the test does not pull in strings for one
// assertion.
func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && indexOf(haystack, needle) >= 0
}

func indexOf(haystack, needle string) int {
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if haystack[i:i+len(needle)] == needle {
			return i
		}
	}
	return -1
}
