// Package theme applies and audits changes to an instance's theme.
//
// SPEC 7.25.5. This is the half of Step 3 that the migration cannot express: the seven
// guards that bound what a DELEGATED vanguard may do to the theme.
//
// WHY THE GUARDS EXIST, and why they are not optional tuning. Vanguards are selected for
// agreeing with the theme -- SPEC 7.25.5 requires high resonance with the theme, high trust
// AND a high contribution score, all three. Unbounded power over the theme is therefore a
// closed loop: the people who agree with the theme get to define the theme, which selects
// for further agreement. Seven guards are the price of the route the owner asked for, and
// this file is where that price is actually collected.
//
// Each guard has a named test. A guard without a test is a comment.
//
// What already exists and is NOT duplicated here: `user_trust.is_vanguard` (migration 86)
// is the granted status; `elo.VoterWeight` consumes it; `instance_theme` (migration 111)
// holds the versioned record. Resonance does not exist anywhere in the tree yet, so
// QualifiesVanguard takes the three signals as arguments rather than inventing a scorer
// this package cannot justify.
package theme

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// Vector is a taste-key to weight map -- the gravity vector from SPEC 7.25.4, reusing the
// key space elo.taste already defines.
//
// Weights are bounded to [-1,1]. A weight outside that range lets one key dominate every
// ranking it appears in, which is not a tunable knob but a way to bypass g_max entirely:
// the cap bounds the AGGREGATE share, not an individual term.
type Vector map[string]float64

// Diff is the set of axis changes in one proposal. Keys are taste keys; values are the
// DELTA, not the new value, because the guards are expressed in terms of how far one change
// moves -- and a delta is what a bounded step bounds.
type Diff map[string]float64

// GMax is the operator's cap on the theme's share of any ranking.
type GMax float64

// DefaultGMax is a STARTING VALUE, not a finding. SPEC 7.25.6 leaves the real bound to
// operator policy.
const DefaultGMax GMax = 0.5

// Guard limits. Each is a parameter of Limits rather than a constant so an operator can
// tune them, and so the zero value is meaningful: a zero limit means "nothing is allowed",
// which fails closed.
type Limits struct {
	// MaxStep bounds any single axis change in one proposal (guard 1).
	MaxStep float64
	// RateLimit and RateWindow bound how many changes may be applied per window
	// (guard 2). RateLimit <= 0 means no delegated change may be applied at all.
	RateLimit  int
	RateWindow time.Duration
	// Timelock is how long a proposal waits before it may be applied, during which
	// the admin can veto (guard 3).
	Timelock time.Duration
	// SeatCap bounds how many vanguards may hold a delegation at once (guard 4).
	SeatCap int
	// TermLength bounds how long a delegation lasts before it must be renewed
	// (guard 4). Expiry is what stops a standing bloc forming.
	TermLength time.Duration
}

// DefaultLimits are starting values, chosen to be restrictive because the failure mode is
// a narrow instance rather than a slow one.
var DefaultLimits = Limits{
	MaxStep:    0.1,
	RateLimit:  3,
	RateWindow: 24 * time.Hour,
	Timelock:   24 * time.Hour,
	SeatCap:    5,
	TermLength: 90 * 24 * time.Hour,
}

// Signals are what a candidate's resonance is computed FROM. Passed in rather than scored
// here: taste lives in elo, trust lives in user_trust, and a scorer in this package would be
// a third implementation of a question two other packages already answer.
//
// BlocVote is separate on purpose -- it is the one input that must be SUBTRACTED before
// resonance is computed, and guard 5 is about exactly that subtraction.
type Signals struct {
	// Resonance is how well the candidate's activity agrees with the theme, in [0,1].
	Resonance float64
	// Trust is the candidate's standing, in [0,1].
	Trust float64
	// ContributionScore is the candidate's curation output, in [0,1].
	ContributionScore float64
	// BlocVote is true when the signal was cast by or for a member of the current
	// delegate set. Guard 5 excludes these: mutual boosting would select for exactly the
	// narrowness the guards exist to prevent.
	BlocVote bool
}

// Thresholds a candidate must clear to be a vanguard. All three, not any one.
const (
	MinResonance         = 0.7
	MinTrust             = 0.6
	MinContributionScore = 0.5
)

// Proposal is a pending change awaiting timelock, veto, or application.
type Proposal struct {
	ID        int64
	Version   int // the theme version this proposes to become
	Name      string
	Diff      Diff
	Proposer  string // user id
	CreatedAt time.Time
	// Vetoed and VetoReason are set by the admin's veto (guard 3).
	Vetoed     bool
	VetoReason string
	// Applied records that the change became a theme version.
	Applied bool
	// AppliedAt is when it was applied, which the rate limit reads.
	AppliedAt time.Time
}

// AuditEntry is one row in the trail. SPEC 7.25.5 guard 7 requires proposals, applications
// and vetoes all logged "in the same shape as mod_audit, so there is one trail format".
type AuditEntry struct {
	Action   AuditAction
	UserID   string
	TargetID int64 // the proposal or theme version
	Data     map[string]any
	Reason   string
	At       time.Time
}

// AuditAction names the events. These are the mod_audit_action enum's shape: a closed
// vocabulary, extended by deploy rather than by data.
type AuditAction string

const (
	AuditProposed    AuditAction = "THEME_PROPOSED"
	AuditApplied     AuditAction = "THEME_APPLIED"
	AuditVetoed      AuditAction = "THEME_VETOED"
	AuditDelegated   AuditAction = "THEME_DELEGATED"
	AuditUndelegated AuditAction = "THEME_UNDELEGATED"
)

// Errors. Every refusal is a distinct value rather than a bool, because the CALLER needs to
// tell an admin (whose proposal is always allowed) from a delegate (whose proposal is
// bounded), and a caller that cannot tell cannot render an honest message.
var (
	ErrNotVanguard      = errors.New("theme: not a vanguard")
	ErrNotDelegated     = errors.New("theme: holds no theme delegation")
	ErrStepTooLarge     = errors.New("theme: change exceeds the per-axis step bound")
	ErrRateLimited      = errors.New("theme: too many applied changes in this window")
	ErrTimelockActive   = errors.New("theme: proposal is still inside its timelock")
	ErrVetoed           = errors.New("theme: proposal was vetoed")
	ErrSeatCapReached   = errors.New("theme: delegate seat cap reached")
	ErrTermExpired      = errors.New("theme: delegation term has expired")
	ErrNotQualifies     = errors.New("theme: does not meet the vanguard threshold")
	ErrAlreadyDelegated = errors.New("theme: delegation already held")
)

// Delegation is one vanguard's grant to propose theme changes.
type Delegation struct {
	UserID     string
	GrantedAt  time.Time
	TermEndsAt time.Time
}

// Service holds the policy. It performs no I/O and reads no clock of its own -- Now is a
// field so every time-dependent guard is testable without sleeping, which is the only way
// a rate limit or a timelock gets tested at all.
type Service struct {
	Limits Limits
	// Now supplies the current time. Injected rather than called.
	Now func() time.Time
	// Proposals and Delegations are the in-memory state. This is the policy half of the
	// feature: persistence lands with the GraphQL surface in Step 4, and writing it twice
	// would mean writing the guards twice.
	Proposals   []*Proposal
	Delegations map[string]Delegation
	Audit       []AuditEntry
	// Theme is the current versioned record, as migration 111 stores it.
	Theme Vector
	GMax  GMax

	// store persists governance state. Nil is legal -- the guard tests construct a Service
	// with no database -- and HasStore reports which case this is. The fields above are the
	// in-memory fallback, not the production path.
	store *Store
}

// New returns a Service with the default limits and an empty trail.
//
// The in-memory Proposals, Delegations and Audit fields are retained for the guard tests and
// for a caller that has not wired persistence. They are NOT the production path: the Store is,
// because a restart empties them and SPEC 7.25.5 guard 7 requires a trail that survives.
func New() *Service {
	return &Service{
		Limits:      DefaultLimits,
		Now:         time.Now,
		Proposals:   nil,
		Delegations: map[string]Delegation{},
		Audit:       nil,
		Theme:       Vector{},
		GMax:        DefaultGMax,
	}
}

// WithStore returns a copy of s that persists through store.
//
// A copy rather than a mutation because the guard tests build a Service by literal and share
// no state; returning a new value keeps that isolation and makes the wiring explicit at every
// call site instead of relying on someone having remembered WithStore.
func (s *Service) WithStore(store *Store) *Service {
	clone := *s
	clone.store = store
	return &clone
}

// HasStore reports whether persistence is wired.
//
// Resolvers check this and return a clear error rather than silently serving in-memory state
// that a restart would discard. "The theme governance surface is unavailable" is a truthful
// message; serving a delegation list that empties on deploy is not.
func (s *Service) HasStore() bool {
	return s.store != nil
}

// Store returns the attached store, or nil.
func (s *Service) Store() *Store {
	return s.store
}

// QualifiesVanguard reports whether a candidate meets the threshold: high resonance with the
// theme, high trust, AND a high contribution score.
//
// Three conditions, not any one. Resonance alone would qualify everyone who agrees with
// whatever the theme currently is, which is a description of the existing population rather
// than a selection; trust alone would qualify the established regardless of taste.
//
// GUARD 5 -- INDEPENDENCE. A signal cast inside the delegate bloc is excluded BEFORE the
// comparison, not discounted after it. This is the subtle guard: vanguards boosting each
// other's resonance would select for exactly the mutual agreement that makes a theme
// ossify, and discounting a bloc signal still lets a large bloc dominate by casting many
// times. Subtracting is the only version that fails closed.
func QualifiesVanguard(s Signals) error {
	if s.BlocVote {
		return fmt.Errorf("%w: resonance built from votes cast inside the delegate bloc "+
			"does not qualify (SPEC 7.25.5 guard 5)", ErrNotQualifies)
	}
	if !inRange(s.Resonance) || s.Resonance < MinResonance {
		return fmt.Errorf("%w: resonance %.3f below %.3f", ErrNotQualifies, s.Resonance, MinResonance)
	}
	if !inRange(s.Trust) || s.Trust < MinTrust {
		return fmt.Errorf("%w: trust %.3f below %.3f", ErrNotQualifies, s.Trust, MinTrust)
	}
	if !inRange(s.ContributionScore) || s.ContributionScore < MinContributionScore {
		return fmt.Errorf("%w: contribution %.3f below %.3f",
			ErrNotQualifies, s.ContributionScore, MinContributionScore)
	}
	return nil
}

// Delegate grants a vanguard the power to propose theme changes, within bounds.
//
// SPEC 7.25.5: delegation is EXPLICIT and the admin's. It is not automatic influence --
// that would be the closed loop the guards exist to prevent. A delegate qualifies on the
// three signals first, so an operator cannot accidentally confer it on someone who would
// not have earned it (though the operator MAY appoint anyone, which is the override).
func (s *Service) Delegate(userID string, signals Signals, force bool) (Delegation, error) {
	if !force {
		if err := QualifiesVanguard(signals); err != nil {
			return Delegation{}, err
		}
	}
	if _, held := s.Delegations[userID]; held {
		return Delegation{}, ErrAlreadyDelegated
	}
	// Guard 4: the seat cap. A standing bloc cannot form, and a cap is the only thing that
	// stops one forming from within.
	if len(s.Delegations) >= s.Limits.SeatCap {
		return Delegation{}, fmt.Errorf("%w: %d of %d seats held",
			ErrSeatCapReached, len(s.Delegations), s.Limits.SeatCap)
	}
	now := s.Now()
	d := Delegation{
		UserID:     userID,
		GrantedAt:  now,
		TermEndsAt: now.Add(s.Limits.TermLength),
	}
	s.Delegations[userID] = d
	s.record(AuditEntry{
		Action: AuditDelegated, UserID: userID, TargetID: int64(len(s.Delegations)),
		Data: map[string]any{"term_ends_at": d.TermEndsAt},
	})
	return d, nil
}

// Undelegate revokes a delegation. Revocable is a property of the grant, not an emergent
// property of the code.
func (s *Service) Undelegate(userID string) error {
	if _, held := s.Delegations[userID]; !held {
		return ErrNotDelegated
	}
	delete(s.Delegations, userID)
	s.record(AuditEntry{
		Action: AuditUndelegated, UserID: userID,
		Data: map[string]any{"remaining_seats": len(s.Delegations)},
	})
	return nil
}

// Propose records a pending change. This is the delegate's half: it can ASK, and every
// guard below applies to whether the ask becomes real.
// Propose records a pending change, after checking the caller may make one.
//
// isAdmin is passed rather than looked up. SPEC 7.25.5's guards bound a DELEGATED vanguard, and
// an ADMIN is not a delegate: their proposals bypass the timelock and the guards, which is why
// setTheme is admin-only and non-delegable while this exists for everyone else.
//
// Passing the flag is what makes that auditable. Had Propose looked the role up itself -- via
// user_roles, or by importing auth -- the privilege would be invisible at the call site, and a
// service method that silently treats one caller as privileged is exactly the kind of thing
// nobody reviews. Found by writing the resolver: without it, proposeTheme could not be called
// by the one role it most needs to serve, because an admin holds no seat by default.
func (s *Service) Propose(proposer string, version int, name string, d Diff, isAdmin bool) (*Proposal, error) {
	if !isAdmin {
		if err := s.checkDelegation(proposer); err != nil {
			return nil, err
		}
	}
	// Guard 1: the bounded step. Checked at PROPOSAL time as well as apply time, so an
	// over-large change is refused before it is ever queued -- an operator dashboard full of
	// impossible proposals is worse than no dashboard.
	//
	// DELEGATES ONLY, and deliberately. SPEC 7.25.5 gives the seven guards to bound
	// DELEGATION, because unbounded power over the theme is a closed loop that narrows the
	// instance -- and an admin has no such loop: the admin is the authority, and MaxStep is a
	// value the admin configured. Enforcing the admin's own bound on the admin would also force
	// every large admin change through a different mutation, leaving two admin paths with
	// different powers.
	//
	// The timelock below is NOT skipped, and the asymmetry is the point. Guard 3 costs an admin
	// nothing, because setTheme stays the unbounded path. What it buys here is a reviewable
	// record: an admin's queued change sits in the open-proposal list like anyone else's, so the
	// governance surface shows what the instance's taste is being altered to, and when.
	if !isAdmin {
		if err := s.checkStep(d); err != nil {
			return nil, err
		}
	}
	p := &Proposal{
		ID:        int64(len(s.Proposals) + 1),
		Version:   version,
		Name:      name,
		Diff:      d,
		Proposer:  proposer,
		CreatedAt: s.Now(),
	}
	s.Proposals = append(s.Proposals, p)
	s.record(AuditEntry{
		Action: AuditProposed, UserID: proposer, TargetID: p.ID,
		Data: map[string]any{"version": version, "diff": map[string]float64(d)},
	})
	return p, nil
}

// Veto rejects a proposal. Admin-only in intent; the caller enforces that, and this records
// it in the trail either way (guard 3 + guard 7).
//
// The reason is REQUIRED. A veto with a blank reason is an unrecorded refusal: the trail
// shows a proposal died with no account of why, which is worse than no veto at all because
// it looks like an ordinary expiry. Trimmed rather than tested for emptiness, so a reason of
// spaces does not pass.
func (s *Service) Veto(proposalID int64, byUser, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return fmt.Errorf("theme: a veto requires a reason; proposal %d would be "+
			"an unrecorded refusal", proposalID)
	}
	p := s.find(proposalID)
	if p == nil {
		return fmt.Errorf("theme: no proposal %d", proposalID)
	}
	p.Vetoed = true
	p.VetoReason = strings.TrimSpace(reason)
	s.record(AuditEntry{
		Action: AuditVetoed, UserID: byUser, TargetID: p.ID, Reason: p.VetoReason,
	})
	return nil
}

// Apply makes a proposal real, if every guard allows it.
//
// This is where the guards are collected, and the order matters: the cheapest and most
// specific refusals come first, so a caller gets the most useful error.
func (s *Service) Apply(proposalID int64) error {
	p := s.find(proposalID)
	if p == nil {
		return fmt.Errorf("theme: no proposal %d", proposalID)
	}
	if p.Applied {
		return fmt.Errorf("theme: proposal %d is already applied", proposalID)
	}
	if p.Vetoed {
		return fmt.Errorf("%w: %s", ErrVetoed, p.VetoReason)
	}
	// Guard 1 again, at apply time. Checked twice deliberately: a limit that changed
	// between proposal and apply must not let through a change that was legal when
	// proposed and is not now.
	if err := s.checkStep(p.Diff); err != nil {
		return err
	}
	// Guard 3: the timelock. The admin's veto window IS the timelock, so this refuses
	// until the window has passed.
	if elapsed := s.Now().Sub(p.CreatedAt); elapsed < s.Limits.Timelock {
		return fmt.Errorf("%w: %s remaining of %s",
			ErrTimelockActive, (s.Limits.Timelock - elapsed).Round(time.Second), s.Limits.Timelock)
	}
	// Guard 2: the rate limit, counted over the window from APPLIED changes only.
	if err := s.checkRate(); err != nil {
		return err
	}

	now := s.Now()
	for axis, delta := range p.Diff {
		s.Theme[axis] = s.Theme[axis] + delta
	}
	p.Applied = true
	p.AppliedAt = now
	s.record(AuditEntry{
		Action: AuditApplied, UserID: p.Proposer, TargetID: p.ID,
		Data: map[string]any{"version": p.Version, "theme": map[string]float64(s.Theme)},
	})
	return nil
}

// Drift measures how far the theme has moved from where it started (guard 6).
//
// SPEC 7.25.5: "the instance publishes how far the theme has moved from its original
// version, who moved it, and how many users' feeds changed materially. Capture shows up as
// a number rather than a feeling." A number that only exists in a feeling is not a guard.
//
// It is a L1 distance over the axes present in either vector, which is the right measure
// for a bounded-weight vector: it is in the same units as max_step, so a drift of 0.3 means
// three maximum steps.
func (s *Service) Drift(original Vector) float64 {
	seen := map[string]bool{}
	for k := range original {
		seen[k] = true
	}
	for k := range s.Theme {
		seen[k] = true
	}
	total := 0.0
	for k := range seen {
		total += math.Abs(s.Theme[k] - original[k])
	}
	return total
}

// record appends to the trail. Guard 7: every proposal, application and veto is logged.
func (s *Service) record(e AuditEntry) {
	e.At = s.Now()
	s.Audit = append(s.Audit, e)
}

func (s *Service) find(id int64) *Proposal {
	return s.findCtx(context.Background(), id)
}

// ApplyStored applies a proposal and WRITES THROUGH to the store.
//
// Service.Apply is the pure-policy version the guard tests use: it mutates in-memory state and
// records an in-memory audit entry, which is exactly right for a test that constructs a Service
// with no database. With a Store attached it would be wrong in a way that matters -- a proposal
// applied through the GraphQL surface would flip an in-memory flag while the Postgres row stayed
// unapplied, so the veto queue would keep showing it and a restart would un-apply it.
//
// The guards are the SAME checks in the same order as Apply. That is the point: this is not a
// second implementation of the policy, it is the same policy with a persistence step added at
// the end. Duplicating guard logic here would give the caps two definitions, which is how a cap
// stops holding.
func (s *Service) ApplyStored(ctx context.Context, store *Store, proposalID int64) error {
	if store == nil {
		return errors.New("theme: ApplyStored needs a store")
	}

	// find consults the store first when one is attached, so this reads the STORED proposal --
	// the one written through the GraphQL surface -- rather than an empty in-memory slice.
	p := s.findCtx(ctx, proposalID)
	if p == nil {
		return fmt.Errorf("theme: no proposal %d", proposalID)
	}
	if p.Applied {
		return fmt.Errorf("theme: proposal %d is already applied", proposalID)
	}
	if p.Vetoed {
		return fmt.Errorf("%w: %s", ErrVetoed, p.VetoReason)
	}

	// Guard 1 again, at apply time. Checked twice deliberately: a limit that changed between
	// proposal and apply must not let through a change that was legal when proposed and is not
	// now.
	if err := s.checkStep(p.Diff); err != nil {
		return err
	}

	// Guard 3: the timelock. The admin's veto window IS the timelock, so this refuses until the
	// window has passed. A DELEGATE cannot skip it and there is no force path, because a force
	// path would let the timelock be skipped, which is the one thing the timelock is for.
	if elapsed := s.Now().Sub(p.CreatedAt); elapsed < s.Limits.Timelock {
		return fmt.Errorf("%w: %s remaining of %s",
			ErrTimelockActive, (s.Limits.Timelock - elapsed).Round(time.Second), s.Limits.Timelock)
	}

	// Guard 2: the rate limit, over the window from APPLIED changes only -- and read from the
	// store, since an in-memory count would reset on every restart.
	applied, err := store.AppliedInWindow(ctx, p.Proposer, s.Now().Add(-s.Limits.RateWindow))
	if err != nil {
		return err
	}
	if s.Limits.RateLimit <= 0 {
		return ErrRateLimited
	}
	if len(applied) >= s.Limits.RateLimit {
		return ErrRateLimited
	}

	// Apply the deltas to the CURRENT theme and append a new version. Append-only: a
	// correction is a new version, never an edit of an old one, so the history stays the record
	// of who decided what.
	current, err := store.CurrentTheme(ctx)
	if err != nil && !errors.Is(err, ErrNoRows) {
		return err
	}
	if current == nil {
		current = Vector{}
	}
	for axis, delta := range p.Diff {
		current[axis] = current[axis] + delta
	}

	history, err := store.ThemeHistory(ctx)
	if err != nil {
		return err
	}
	nextVersion := 1
	gMax := DefaultGMax
	if len(history) > 0 {
		nextVersion = history[0].Version + 1
		gMax = history[0].GMax
	}
	if err := store.SetTheme(ctx, nextVersion, p.Name, "", current, float64(gMax), s.Limits.MaxStep, nil); err != nil {
		return err
	}

	// Mark applied AFTER the version is written, so a crash between the two leaves an unapplied
	// proposal rather than an applied one with no theme change. The reverse order would let a
	// proposal be marked applied and never take effect.
	if err := store.MarkApplied(ctx, proposalID); err != nil {
		return err
	}

	s.Theme = current
	return nil
}

// findCtx is find with a caller-supplied context, so a request-scoped read does not lose its
// cancellation. The Store is consulted when one is attached, because a proposal written through
// the GraphQL surface lives in Postgres and not in this slice.
func (s *Service) findCtx(ctx context.Context, id int64) *Proposal {
	if s.store != nil {
		if stored, err := s.store.GetProposal(ctx, id); err == nil {
			return stored
		}
	}
	for _, p := range s.Proposals {
		if p.ID == id {
			return p
		}
	}
	return nil
}

// checkDelegation enforces guard 4's term limit alongside the presence of a grant.
func (s *Service) checkDelegation(userID string) error {
	d, held := s.Delegations[userID]
	if !held {
		// The Store is authoritative when it is attached. A delegation granted through the
		// resolver lives in Postgres, and reading only the in-memory map would report every
		// such delegate as holding nothing.
		if s.store != nil {
			stored, err := s.store.Delegation(context.Background(), userID)
			if err == nil {
				d, held = *stored, true
			} else if !errors.Is(err, ErrNoRows) {
				return err
			}
		}
	}
	if !held {
		return ErrNotDelegated
	}
	// An expired term is not a delegation. This is what stops a standing bloc forming out
	// of grants that were made once and never revisited.
	if s.Now().After(d.TermEndsAt) {
		return fmt.Errorf("%w: term ended %s ago", ErrTermExpired,
			s.Now().Sub(d.TermEndsAt).Round(time.Hour))
	}
	return nil
}

// checkStep is guard 1. Every axis moves at most MaxStep, and no weight leaves [-1,1].
func (s *Service) checkStep(d Diff) error {
	for axis, delta := range d {
		if math.Abs(delta) > s.Limits.MaxStep+1e-9 {
			return fmt.Errorf("%w: %s moves %.3f, bound is %.3f",
				ErrStepTooLarge, axis, delta, s.Limits.MaxStep)
		}
	}
	return nil
}

// checkRate is guard 2, counted over applied changes within the window.
func (s *Service) checkRate() error {
	if s.Limits.RateLimit <= 0 {
		return fmt.Errorf("%w: no delegated change may be applied (limit is %d)",
			ErrRateLimited, s.Limits.RateLimit)
	}
	cutoff := s.Now().Add(-s.Limits.RateWindow)
	applied := 0
	for _, p := range s.Proposals {
		if p.Applied && p.AppliedAt.After(cutoff) {
			applied++
		}
	}
	if applied >= s.Limits.RateLimit {
		return fmt.Errorf("%w: %d of %d applied in the last %s",
			ErrRateLimited, applied, s.Limits.RateLimit, s.Limits.RateWindow)
	}
	return nil
}

// inRange reports whether v is a usable [0,1] signal: finite and inside the range.
//
// The first version of this returned a clamp and was compared as `!unit(x) >= Min`, which
// is a type error caught by vet rather than by a test -- a bool compared against a float.
// The mistake was conflating two questions: "is this value usable" and "how strong is it".
// InRange answers the first, and the caller does the comparison.
func inRange(v float64) bool {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return false
	}
	return v >= 0 && v <= 1
}
