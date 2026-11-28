//go:build integration

package api_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stashapp/stash-box/internal/config"
	dbtest "github.com/stashapp/stash-box/internal/database/testutil"
)

func TestTier2RefusesSignupWithoutAnInviteEvenWhenTheFlagIsOff(t *testing.T) {
	ctx := context.Background()
	fac := dbtest.Factory()

	oldInvite := config.C.RequireInvite
	config.C.RequireInvite = false
	t.Cleanup(func() { config.C.RequireInvite = oldInvite })

	// Drive the real singleton state row rather than poking an in-memory variable,
	// so this test proves the same path production uses after the daily refresh.
	setTier := func(tier int) {
		if _, err := dbtest.DB().Exec(ctx,
			"UPDATE access_tier_state SET tier = $1", tier); err != nil {
			t.Fatalf("set tier: %v", err)
		}
		if err := fac.Access().Load(ctx); err != nil {
			t.Fatalf("load tier: %v", err)
		}
	}
	t.Cleanup(func() { setTier(0) })

	setTier(1)
	if _, err := fac.User().NewUser(ctx, "tier1-open-signup@example.test", nil); err != nil {
		t.Fatalf("tier 1 with require_invite off must accept a keyless signup: %v", err)
	}

	setTier(2)
	_, err := fac.User().NewUser(ctx, "tier2-closed-signup@example.test", nil)
	if err == nil {
		t.Fatal("tier 2 accepted a keyless signup with require_invite off")
	}
	if !strings.Contains(err.Error(), "invite key required") {
		t.Fatalf("unexpected error: %v", err)
	}
}
