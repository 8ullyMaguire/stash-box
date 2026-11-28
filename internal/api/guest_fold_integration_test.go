//go:build integration

package api_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/config"
	dbtest "github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/dataloader"
	"github.com/stashapp/stash-box/internal/gates"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/user"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var nextFoldCounter atomic.Int64

func TestGuestVoteFoldsAtActivationAndIsQuarantinedUntilThen(t *testing.T) {
	old := *config.C
	oldTiers := append([]config.AccessTierConfig(nil), config.C.AccessTiers...)
	defer func() { *config.C = old; config.C.AccessTiers = oldTiers }()
	config.C.PublicAccess = true
	config.C.RequireInvite = false
	config.C.RequireActivation = false
	config.C.AccessTiers[0].GuestWrites = true
	config.C.AccessTiers[0].VoteMinLevel = 0
	gates.MarkEnforced("guest_writes", "test")

	n := nextFoldCounter.Add(1)
	visitor := fmt.Sprintf("fold-guest-%d", n)
	admin := asAdmin(t)
	edit, err := admin.createTestTagEdit(models.OperationEnumCreate, nil, nil)
	require.NoError(t, err)

	guestCtx := context.WithValue(context.Background(), auth.ContextRoles,
		[]models.RoleEnum{models.RoleEnumRead, models.RoleEnumVote})
	guestCtx = context.WithValue(guestCtx, auth.ContextGuestID, visitor)
	guestCtx = context.WithValue(guestCtx, auth.ContextTrustLevel, 0)
	guestCtx = context.WithValue(guestCtx, dataloader.GetLoadersKey(),
		dataloader.GetLoaders(guestCtx, *dbtest.Factory()))
	_, err = admin.resolver.Mutation().EditVote(guestCtx, models.EditVoteInput{
		ID: edit.ID, Vote: models.VoteTypeEnumAccept,
	})
	require.NoError(t, err, "guest vote was refused")

	countCounted := func(ctx context.Context) int {
		var c int
		require.NoError(t, dbtest.DB().QueryRow(ctx,
			"SELECT count(*) FROM edit_votes WHERE edit_id = $1 AND guest_id IS NULL", edit.ID).Scan(&c))
		return c
	}
	assert.Equal(t, 0, countCounted(context.Background()), "quarantined guest vote was counted")

	name := fmt.Sprintf("fold-member-%d", n)
	key, err := admin.resolver.Mutation().NewUser(context.Background(), models.NewUserInput{
		Email: name + "@example.com",
	})
	require.NoError(t, err)
	require.NotNil(t, key)

	activationCtx := context.WithValue(context.Background(), auth.ContextGuestID, visitor)
	member, err := admin.resolver.Mutation().ActivateNewUser(activationCtx, models.ActivateNewUserInput{
		Name: name, ActivationKey: *key, Password: "pw-" + name,
	})
	require.NoError(t, err, "activation with a guest fold failed")

	var userID uuid.NullUUID
	var guestID *string
	err = dbtest.DB().QueryRow(context.Background(),
		"SELECT user_id, guest_id FROM edit_votes WHERE edit_id = $1 AND vote = 'ACCEPT'",
		edit.ID).Scan(&userID, &guestID)
	require.NoError(t, err)
	assert.Equal(t, member.ID, userID.UUID, "fold did not re-parent the guest vote")
	assert.True(t, userID.Valid, "fold left the vote with no user")
	assert.Nil(t, guestID, "fold did not clear guest_id")
	assert.Equal(t, 1, countCounted(context.Background()), "folded vote was not counted")

	var trustEvents int
	require.NoError(t, dbtest.DB().QueryRow(context.Background(),
		"SELECT count(*) FROM trust_events WHERE user_id = $1", member.ID).Scan(&trustEvents))
	assert.Zero(t, trustEvents, "fold credited trust; GS-2 allows tenure, never score")

	q := queries.New(dbtest.DB())
	require.NoError(t, user.FoldGuestVotes(context.Background(), q, visitor, member.ID),
		"second fold should be a no-op, not an error")
	assert.Equal(t, 1, countCounted(context.Background()), "second fold changed the tally")

	probe := fmt.Sprintf("guest_fold_probe_%d", n)
	_, err = dbtest.DB().Exec(context.Background(),
		fmt.Sprintf("CREATE TABLE %s (guest_id text)", probe))
	require.NoError(t, err)
	defer func() {
		_, _ = dbtest.DB().Exec(context.Background(), fmt.Sprintf("DROP TABLE IF EXISTS %s", probe))
	}()
	err = user.FoldGuestVotes(context.Background(), q, visitor, member.ID)
	require.Error(t, err, "unhandled guest_id column was accepted")
	assert.Contains(t, err.Error(), probe)
}
