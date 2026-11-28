//go:build integration

package api_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/config"
	dbtest "github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/dataloader"
	"github.com/stashapp/stash-box/internal/gates"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/service/access"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGuestVoteWritesOneRowAndRefusesADuplicate(t *testing.T) {
	old := *config.C
	oldTiers := append([]config.AccessTierConfig(nil), config.C.AccessTiers...)
	defer func() { *config.C = old; config.C.AccessTiers = oldTiers }()
	config.C.PublicAccess = true
	config.C.AccessTiers[0].GuestWrites = true
	config.C.AccessTiers[0].VoteMinLevel = 0
	gates.MarkEnforced("guest_writes", "test")

	pt := createEditTestRunner(t)
	edit, err := pt.createTestTagEdit(models.OperationEnumCreate, nil, nil)
	require.NoError(t, err)

	visitor := fmt.Sprintf("guest-%d", uuidCounter())
	ctx := context.WithValue(context.Background(), auth.ContextRoles,
		[]models.RoleEnum{models.RoleEnumRead, models.RoleEnumVote})
	ctx = context.WithValue(ctx, auth.ContextGuestID, visitor)
	ctx = context.WithValue(ctx, auth.ContextTrustLevel, 0)
	ctx = context.WithValue(ctx, dataloader.GetLoadersKey(),
		dataloader.GetLoaders(ctx, *dbtest.Factory()))
	t.Logf("guest=%v allowed=%v gate=%v min=%d", func() bool { _, ok := auth.GuestID(ctx); return ok }(),
		access.GuestWritesAllowed(), gates.IsEnforced("guest_writes"),
		access.CurrentPolicy().VoteMinLevel)

	_, err = pt.resolver.Mutation().EditVote(ctx, models.EditVoteInput{
		ID: edit.ID, Vote: models.VoteTypeEnumAccept,
	})
	require.NoError(t, err, "first guest vote was refused")

	var count int
	err = dbtest.DB().QueryRow(ctx,
		"SELECT count(*) FROM edit_votes WHERE edit_id = $1 AND guest_id = $2 AND user_id IS NULL",
		edit.ID, visitor).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "guest vote did not write exactly one row")

	_, err = pt.resolver.Mutation().EditVote(ctx, models.EditVoteInput{
		ID: edit.ID, Vote: models.VoteTypeEnumAccept,
	})
	require.Error(t, err, "a second vote by the same guest was accepted")
	err = dbtest.DB().QueryRow(ctx,
		"SELECT count(*) FROM edit_votes WHERE edit_id = $1 AND guest_id = $2",
		edit.ID, visitor).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "refused duplicate still wrote a row")
}

var nextGuestCounter atomic.Int64

func uuidCounter() int64 {
	return nextGuestCounter.Add(1)
}
