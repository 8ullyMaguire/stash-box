//go:build integration

package api_test

import (
	"context"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"

	dbtest "github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/queries"
)

func TestMAUCountsWritersNotReadersBotsOrOldRows(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()

	newUser := func(name string, bot bool) uuid.UUID {
		id := uuid.Must(uuid.NewV4())
		_, err := db.Exec(ctx, `INSERT INTO users
			(id, name, password_hash, email, api_key, last_api_call, created_at, updated_at)
			VALUES ($1, $2, 'x', $3, $4, now(), now(), now())`,
			id, name, name+"@example.test", uuid.Must(uuid.NewV4()).String())
		require.NoError(t, err)
		if bot {
			_, err = db.Exec(ctx, `INSERT INTO user_roles (user_id, role) VALUES ($1, 'BOT')`, id)
			require.NoError(t, err)
		}
		return id
	}

	writer1 := newUser("mau-writer-edit", false)
	writer2 := newUser("mau-writer-vote", false)
	writer3 := newUser("mau-writer-trust", false)
	_ = newUser("mau-reader-only", false) // last_api_call today, no write
	bot := newUser("mau-bot-writer", true)
	old := newUser("mau-old-writer", false)

	editID := uuid.Must(uuid.NewV4())
	insertEdit := func(id, userID uuid.UUID, at time.Time) {
		_, err := db.Exec(ctx, `INSERT INTO edits
			(id, user_id, operation, target_type, status, created_at, updated_at)
			VALUES ($1, $2, 'UPDATE', 'performer', 'PENDING', $3, $3)`,
			id, userID, at)
		require.NoError(t, err)
	}
	insertEdit(editID, writer1, time.Now().UTC())
	insertEdit(uuid.Must(uuid.NewV4()), bot, time.Now().UTC())
	insertEdit(uuid.Must(uuid.NewV4()), old, time.Now().UTC().AddDate(0, 0, -40))

	_, err := db.Exec(ctx, `INSERT INTO edit_votes (edit_id, user_id, created_at, vote)
		VALUES ($1, $2, now(), 'ACCEPT')`, editID, writer2)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO trust_events (user_id, kind, delta, created_at)
		VALUES ($1, 'edit_approved', 1, now())`, writer3)
	require.NoError(t, err)

	got, err := queries.New(db).AccessMAU(ctx, time.Now().UTC().AddDate(0, 0, -30))
	require.NoError(t, err)
	require.Equal(t, int64(3), got,
		"three writers in-window; the reader, bot and out-of-window writer are excluded")
}
