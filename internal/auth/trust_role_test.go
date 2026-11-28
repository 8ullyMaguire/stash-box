package auth

import (
	"context"
	"testing"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/gates"
	"github.com/stashapp/stash-box/internal/models"
)

func withTrustFloor(t *testing.T, field string, level int) func() {
	t.Helper()
	old := *config.C
	oldTiers := append([]config.AccessTierConfig(nil), config.C.AccessTiers...)
	t.Cleanup(func() { *config.C = old; config.C.AccessTiers = oldTiers })
	switch field {
	case "vote":
		config.C.AccessTiers[0].VoteMinLevel = level
	case "edit":
		config.C.AccessTiers[0].EditMinLevel = level
	case "upload":
		config.C.AccessTiers[0].UploadMinLevel = level
	}
	gates.MarkEnforced("vote_min_level", "test")
	return func() {}
}

func TestTrustMinimumRefusesAUserBelowTheFloor(t *testing.T) {
	withTrustFloor(t, "vote", 1)
	ctx := context.WithValue(context.Background(), ContextRoles, []models.RoleEnum{models.RoleEnumVote})
	ctx = context.WithValue(ctx, ContextTrustLevel, 0)
	if err := ValidateRoleWithTrust(ctx, models.RoleEnumVote); err == nil {
		t.Fatal("level 0 voter was accepted when vote_min_level is 1")
	}
}

func TestTrustMinimumAcceptsAUserAtTheFloor(t *testing.T) {
	withTrustFloor(t, "vote", 1)
	ctx := context.WithValue(context.Background(), ContextRoles, []models.RoleEnum{models.RoleEnumVote})
	ctx = context.WithValue(ctx, ContextTrustLevel, 1)
	if err := ValidateRoleWithTrust(ctx, models.RoleEnumVote); err != nil {
		t.Fatalf("level 1 voter was refused: %v", err)
	}
}

func TestAPIKeyTrustFloorRefusesBelow(t *testing.T) {
	if err := ValidateAPIKeyTrust(0, 1); err == nil {
		t.Fatal("API key at level 0 was accepted when api_key_min_level is 1")
	}
	if err := ValidateAPIKeyTrust(1, 1); err != nil {
		t.Fatalf("API key at the floor was refused: %v", err)
	}
}

func TestBackgroundContextDoesNotInheritATrustFloor(t *testing.T) {
	withTrustFloor(t, "vote", 1)
	if err := ValidateRoleWithTrust(context.Background(), models.RoleEnumVote); err == nil {
		t.Fatal("background context inherited a vote grant")
	}
}
