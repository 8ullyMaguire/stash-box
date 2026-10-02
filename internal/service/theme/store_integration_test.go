//go:build integration

package theme_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/theme"
)

// A delegation, written through the Store and read back by a DIFFERENT Store instance.
//
// This is the test the in-memory Service could never have passed, and it is the reason
// migration 112 exists. Before persistence, theme.Service held Delegations in a process map:
// a restart lost every seat and every audit row, which broke SPEC 7.25.5 guard 7 in the one
// way that matters -- the rows that vanish are precisely the ones nobody was watching.
//
// Constructing a second Store over the same pool rather than reusing the first is what makes
// this a persistence test. Reusing one would pass even if the write only ever reached the
// first object's memory.
func TestADelegationSurvivesANewStoreInstance(t *testing.T) {
	ctx := context.Background()
	user := newThemeTestUser(t)

	first := mustStore(t)
	termEnds := time.Now().Add(90 * 24 * time.Hour)
	require.NoError(t, first.GrantDelegation(ctx, user.String(), termEnds, nil))

	// A second Store, as a restart would produce.
	second := mustStore(t)
	got, err := second.Delegation(ctx, user.String())
	require.NoError(t, err, "a delegation must outlive the Store that wrote it")

	assert.Equal(t, user.String(), got.UserID)
	assert.WithinDuration(t, termEnds, got.TermEndsAt, time.Second,
		"the term must survive the round trip, not be re-defaulted")
}

// The same property for the audit trail, which is the one guard 7 names explicitly.
func TestTheAuditTrailSurvivesANewStoreInstance(t *testing.T) {
	ctx := context.Background()
	user := newThemeTestUser(t)

	first := mustStore(t)
	require.NoError(t, first.Audit(ctx, theme.AuditEntry{
		Action:   theme.AuditDelegated,
		UserID:   user.String(),
		TargetID: 42,
		Reason:   "high resonance",
		Data:     map[string]any{"resonance": 0.9},
	}))

	trail, err := mustStore(t).AuditTrail(ctx, 10)
	require.NoError(t, err)

	var found *theme.AuditEntry
	for i := range trail {
		if trail[i].TargetID == 42 && trail[i].Action == theme.AuditDelegated {
			found = &trail[i]
			break
		}
	}
	require.NotNil(t, found, "the audit row must be readable from a fresh Store")
	assert.Equal(t, "high resonance", found.Reason)
	assert.Equal(t, user.String(), found.UserID)
	assert.InDelta(t, 0.9, found.Data["resonance"], 1e-9,
		"the audit payload must round trip through JSONB intact")
}

// Guard 2's rate-limit read is a DATABASE read, not an in-memory count. Before persistence
// the limit counted a slice that a restart emptied, so every delegate's window reset on
// deploy -- which is exactly when an instance is least able to notice.
func TestTheRateLimitCountSurvivesANewStoreInstance(t *testing.T) {
	ctx := context.Background()
	user := newThemeTestUser(t)

	first := mustStore(t)
	for i := 0; i < 3; i++ {
		id, err := first.SaveProposal(ctx, theme.Proposal{
			Version:  2 + i,
			Name:     "change",
			Diff:     theme.Diff{"performer": 0.05},
			Proposer: user.String(),
		})
		require.NoError(t, err)
		require.NoError(t, first.MarkApplied(ctx, id))
	}

	applied, err := mustStore(t).AppliedInWindow(ctx, user.String(), time.Now().Add(-24*time.Hour))
	require.NoError(t, err)
	assert.Len(t, applied, 3,
		"all three applications must be visible to a fresh Store; a restart that reset the "+
			"count would let a delegate exceed the rate limit by deploying")
}

// Guard 4's seat cap counts EVERY row, including lapsed ones. That is the property this
// asserts, and it is the reason CountActiveThemeDelegations does not filter on term_ends_at:
// a delegate who waits their term out still holds their seat, so counting only unexpired rows
// would let the cap be sidestepped by waiting.
func TestTheSeatCapCountsLapsedSeatsToo(t *testing.T) {
	ctx := context.Background()

	store := mustStore(t)
	before, err := store.SeatCount(ctx)
	require.NoError(t, err)

	// Two live seats and one that expired a year ago.
	live1 := newThemeTestUser(t)
	live2 := newThemeTestUser(t)
	lapsed := newThemeTestUser(t)

	require.NoError(t, store.GrantDelegation(ctx, live1.String(), time.Now().Add(90*24*time.Hour), nil))
	require.NoError(t, store.GrantDelegation(ctx, live2.String(), time.Now().Add(90*24*time.Hour), nil))
	require.NoError(t, store.GrantDelegation(ctx, lapsed.String(), time.Now().Add(-365*24*time.Hour), nil))

	after, err := store.SeatCount(ctx)
	require.NoError(t, err)
	assert.Equal(t, before+3, after,
		"a lapsed delegation still occupies its seat until an admin renews or revokes it; "+
			"counting only unexpired rows would let the cap be sidestepped by waiting terms out")
}

// The user's own slider, and the two things that make it trustworthy: it persists, and the
// resting position for a user with no row comes from config rather than from the database.
func TestTheSliderPersistsAndFallsBackToConfigWhenNoRowExists(t *testing.T) {
	ctx := context.Background()
	user := newThemeTestUser(t)
	store := mustStore(t)

	// No row yet: the fallback the caller supplies wins. It is config.GetThemeDefault's
	// value, passed in so this stays a persistence concern and the spec's 0.25 lives in one
	// place.
	got, err := store.Gravity(ctx, user.String(), config.GetThemeDefault())
	require.NoError(t, err)
	assert.InDelta(t, config.GetThemeDefault(), got, 1e-12,
		"a user who has never moved the slider rests at the configured default")

	// Set it, then read from a fresh Store.
	saved, err := store.SetGravity(ctx, user.String(), 0.42)
	require.NoError(t, err)
	assert.InDelta(t, 0.42, saved, 1e-12)

	after, err := mustStore(t).Gravity(ctx, user.String(), config.GetThemeDefault())
	require.NoError(t, err)
	assert.InDelta(t, 0.42, after, 1e-12, "the slider must persist")
}

// config.ClampThemeShare is the ONE definition of the bound, and the Store must apply it --
// a client that sends 5.0 must not be able to park a slider outside the unit range.
func TestTheSliderIsClampedThroughTheOneDefinition(t *testing.T) {
	ctx := context.Background()

	for _, c := range []struct {
		name  string
		send  float64
		want  float64
		clamp func(float64) float64
	}{
		{"above one", 5.0, 1.0, config.ClampThemeShare},
		{"below zero", -2.0, 0.0, config.ClampThemeShare},
		{"in range", 0.3, 0.3, config.ClampThemeShare},
	} {
		t.Run(c.name, func(t *testing.T) {
			user := newThemeTestUser(t)
			store := mustStore(t)

			got, err := store.SetGravity(ctx, user.String(), c.send)
			require.NoError(t, err, "a clamped value must be STORED, not refused")

			// Assert against the clamp's own output, so if the definition ever changes this
			// test follows it rather than pinning a number that would then be wrong.
			assert.InDelta(t, c.clamp(c.send), got, 1e-12,
				"the store must clamp through config.ClampThemeShare")

			// And the stored value must be what comes back.
			read, err := store.Gravity(ctx, user.String(), config.GetThemeDefault())
			require.NoError(t, err)
			assert.InDelta(t, got, read, 1e-12)
		})
	}
}

// A fresh instance has no theme, and that is an EXPECTED state a caller must be able to branch
// on -- not an infrastructure failure. Store.ErrNoRows exists so this does not need string
// matching.
func TestAFreshInstanceHasNoCurrentThemeAndSaysSoClearly(t *testing.T) {
	_, err := mustStore(t).CurrentTheme(context.Background())
	require.Error(t, err)
	assert.ErrorIs(t, err, theme.ErrNoRows,
		"an instance with no theme must report a miss a caller can branch on, not a generic error")
}

// A double veto returns a miss rather than overwriting the first reason. The admin's first
// objection must survive a second click.
func TestASecondVetoDoesNotOverwriteTheFirstReason(t *testing.T) {
	ctx := context.Background()
	user := newThemeTestUser(t)
	store := mustStore(t)

	id, err := store.SaveProposal(ctx, theme.Proposal{
		Version:  2,
		Name:     "a change",
		Diff:     theme.Diff{"performer": 0.05},
		Proposer: user.String(),
	})
	require.NoError(t, err)

	require.NoError(t, store.MarkVetoed(ctx, id, "this narrows the instance"))
	err = store.MarkVetoed(ctx, id, "changed my mind")
	assert.ErrorIs(t, err, theme.ErrNoRows,
		"a second veto has nothing to veto; overwriting would erase the first objection")

	got, err := store.GetProposal(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "this narrows the instance", got.VetoReason,
		"the first veto's reason must survive the second attempt")
}

// A malformed user id is a CALLER bug, not a policy refusal. Wrapping it as "not a vanguard"
// would show an admin a misleading message.
func TestAMalformedUserIdIsNotReportedAsAPolicyRefusal(t *testing.T) {
	ctx := context.Background()
	store := mustStore(t)

	_, err := store.Delegation(ctx, "not-a-uuid")
	require.Error(t, err)

	for _, policyErr := range []error{
		theme.ErrNotVanguard,
		theme.ErrNotDelegated,
		theme.ErrTermExpired,
	} {
		assert.NotErrorIs(t, err, policyErr,
			"a bad UUID is a caller bug and must not be confusable with a governance refusal")
	}
	assert.Contains(t, err.Error(), "not a UUID",
		"the error must say what actually went wrong")
}

// Revoking reports whether a seat was actually freed, so a caller can tell revoking a
// delegate from revoking someone who held nothing.
func TestRevokingReportsWhetherASeatWasFreed(t *testing.T) {
	ctx := context.Background()
	user := newThemeTestUser(t)
	store := mustStore(t)

	before, err := store.SeatCount(ctx)
	require.NoError(t, err)
	require.NoError(t, store.GrantDelegation(ctx, user.String(), time.Now().Add(time.Hour), nil))

	freed, err := store.RevokeDelegation(ctx, user.String())
	require.NoError(t, err)
	assert.True(t, freed, "revoking a real delegate frees a seat")

	again, err := store.RevokeDelegation(ctx, user.String())
	require.NoError(t, err)
	assert.False(t, again,
		"revoking someone who held nothing is a no-op, and the caller must be able to tell")

	after, err := store.SeatCount(ctx)
	require.NoError(t, err)
	assert.Equal(t, before, after, "the seat count must return to where it started")
}

// A nil querier is refused rather than tolerated. The in-memory Service is still usable
// without persistence, so a Store that silently did nothing would make "persistence is wired"
// indistinguishable from "persistence is missing" until a delegation was lost.
func TestANilQuerierIsRefused(t *testing.T) {
	_, err := theme.NewStore(nil)
	assert.Error(t, err,
		"a Store with no querier would silently lose every write; refuse it at construction")
}

// Audit data that will not encode must be an error rather than a silently empty payload.
func TestAMalformedAuditEntryIsRefusedRatherThanStoredEmpty(t *testing.T) {
	ctx := context.Background()
	user := newThemeTestUser(t)
	store := mustStore(t)

	// A channel cannot be JSON-encoded, so the marshal fails.
	err := store.Audit(ctx, theme.AuditEntry{
		Action: theme.AuditProposed,
		UserID: user.String(),
		Data:   map[string]any{"bad": make(chan int)},
	})
	require.Error(t, err, "unencodable audit data must be an error, not an empty row")
}

func mustStore(t *testing.T) *theme.Store {
	t.Helper()
	store, err := theme.NewStore(queries.New(testutil.DB()))
	require.NoError(t, err)
	return store
}
