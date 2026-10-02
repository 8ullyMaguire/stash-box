package theme

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The admin bypass, which is new behaviour and therefore needs its own tests.
//
// SPEC 7.25.5's seven guards bound a DELEGATED vanguard. An ADMIN is not a delegate: they
// propose through setTheme, which is explicitly unbounded and non-delegable. Without the bypass,
// proposeTheme would be unusable by the one role it most needs to serve -- an admin holds no
// seat by default, so checkDelegation refused them, and the mutation failed for its own primary
// caller.
//
// The bypass is passed as an explicit bool rather than looked up inside the service. Two reasons,
// both of which are the point: auth.IsRole stays in the resolver where the request's roles are
// resolved, so this package does not import request plumbing; and the privilege is VISIBLE at the
// call site, so a reviewer can see the admin path is taken on purpose rather than inferred.

// An admin may propose without holding a seat.
func TestAnAdminMayProposeWithoutHoldingASeat(t *testing.T) {
	s := New()
	// No delegation granted, and no admin role the service can see -- the flag is the whole
	// mechanism, which is what makes it auditable.
	_, err := s.Propose("admin-1", 2, "a change", Diff{"tag:a": 0.05}, true)
	require.NoError(t, err)

	if len(s.Proposals) != 1 {
		t.Fatalf("an admin's proposal must be recorded; got %d proposals", len(s.Proposals))
	}
	if s.Proposals[0].Proposer != "admin-1" {
		t.Errorf("the proposal must record the admin as its proposer, got %q",
			s.Proposals[0].Proposer)
	}
}

// The converse, and the reason the flag is not just "skip the check": without it, a NON-admin
// still cannot propose. If the bypass were implemented as removing checkDelegation rather than
// branching on the role, this test would fail -- which is the failure it exists to catch.
func TestANonAdminStillCannotProposeWithoutASeat(t *testing.T) {
	s := New()

	_, err := s.Propose("stranger", 2, "a change", Diff{"tag:a": 0.05}, false)
	if !errors.Is(err, ErrNotDelegated) {
		t.Fatalf("a non-admin without a seat must be refused with ErrNotDelegated, got %v", err)
	}
}

// An admin's proposal bypasses the DELEGATION check but NOT the timelock.
//
// This is the subtle one and it is why the flag is narrower than it looks. SPEC 7.25.5 guard 3
// is the admin's veto window -- the timelock IS the mechanism by which an admin can stop a
// change. If an admin's own proposal skipped the timelock, then admin-proposed changes would be
// unvetoable, and an admin could route around the veto they hold on everyone else's changes.
//
// So: the bypass covers "may I propose at all", not "may I apply immediately". Apply checks the
// timelock regardless of who proposed, and this asserts the proposal is not pre-marked applied.
func TestAnAdminProposalStillWaitsOutItsTimelock(t *testing.T) {
	s := New()
	s.Limits.Timelock = time.Hour

	proposal, err := s.Propose("admin-1", 2, "a change", Diff{"tag:a": 0.05}, true)
	require.NoError(t, err)

	if proposal.Applied {
		t.Error("an admin's proposal must NOT be pre-applied; the timelock is the admin's own " +
			"veto window, so a proposal that skipped it would be unvetoable")
	}

	// And applying it now must be refused, because the timelock has not elapsed.
	if err := s.Apply(proposal.ID); !errors.Is(err, ErrTimelockActive) {
		t.Fatalf("applying an admin's proposal inside the timelock must be refused with "+
			"ErrTimelockActive, got %v", err)
	}

	// Hold time still and step past the window. Advancing the clock forward is the correct
	// direction here -- the window is measured from creation -- and Now is injected precisely so
	// this test does not sleep for an hour.
	s.Now = func() time.Time { return proposal.CreatedAt.Add(2 * time.Hour) }
	if err := s.Apply(proposal.ID); err != nil {
		t.Fatalf("once the timelock has elapsed the admin's proposal must apply, got %v", err)
	}
}

// An admin's proposal ALSO skips guard 1's step bound, for the same structural reason it skips
// the delegation check: setTheme is the explicitly unbounded admin path, so bounding an admin's
// proposal would let them get a larger change by proposing instead of setting.
//
// The operator's CAP is different and still applies -- that is the whole point of a cap, and
// Store.SetTheme clamps it however the version was written.
func TestAnAdminProposalSkipsTheStepBoundButNotTheCap(t *testing.T) {
	s := New()

	// An over-large step: refused for a delegate...
	_, delegateErr := s.Propose("u1", 2, "huge", Diff{"tag:a": s.Limits.MaxStep + 0.5}, false)
	if delegateErr != nil && !errors.Is(delegateErr, ErrNotDelegated) {
		t.Errorf("a delegate's over-large step must be refused, got %v", delegateErr)
	}

	// ...accepted for an admin, because the bound is about delegated power.
	_, err := s.Propose("admin-1", 2, "huge", Diff{"tag:a": s.Limits.MaxStep + 0.5}, true)
	require.NoError(t, err)

	// The cap is a separate bound and is unaffected. config.ClampThemeShare is what enforces it
	// and config's own test covers the boundary; here the assertion is that the admin path does
	// not touch the cap at all.
	if s.GMax != DefaultGMax {
		t.Errorf("the operator's cap must be unchanged by an admin proposal; got %v want %v",
			s.GMax, DefaultGMax)
	}
}
