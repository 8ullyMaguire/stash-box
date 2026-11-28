package api

import (
	"context"
	"testing"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/models"
)

func TestEloMatchupRefusesAGuestClearlyInsteadOfPanicking(t *testing.T) {
	ctx := context.WithValue(context.Background(), auth.ContextRoles,
		[]models.RoleEnum{models.RoleEnumRead, models.RoleEnumVote})
	ctx = context.WithValue(ctx, auth.ContextGuestID, "guest-elo")
	ctx = context.WithValue(ctx, auth.ContextTrustLevel, 0)

	defer func() {
		if rec := recover(); rec != nil {
			t.Fatalf("eloMatchup panicked for a guest: %v", rec)
		}
	}()
	got, err := (&queryResolver{}).EloMatchup(ctx, models.EloEntityTypePerformer)
	if err == nil {
		t.Fatalf("guest was accepted by eloMatchup: %+v", got)
	}
}
