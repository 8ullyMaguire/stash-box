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
	q := queries.New(db)
	base, err := q.AccessMAUWrites(ctx, time.Now().UTC().AddDate(0, 0, -30))
	require.NoError(t, err)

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
		_, err = db.Exec(ctx, `INSERT INTO edits
			(id, user_id, operation, target_type, status, created_at, updated_at)
			VALUES ($1, $2, 'UPDATE', 'performer', 'PENDING', $3, $3)`,
			id, userID, at)
		require.NoError(t, err)
	}
	insertEdit(editID, writer1, time.Now().UTC())
	insertEdit(uuid.Must(uuid.NewV4()), bot, time.Now().UTC())
	insertEdit(uuid.Must(uuid.NewV4()), old, time.Now().UTC().AddDate(0, 0, -40))

	_, err = db.Exec(ctx, `INSERT INTO edit_votes (edit_id, user_id, created_at, vote)
		VALUES ($1, $2, now(), 'ACCEPT')`, editID, writer2)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO trust_events (user_id, kind, delta, created_at)
		VALUES ($1, 'edit_approved', 1, now())`, writer3)
	require.NoError(t, err)

	got, err := q.AccessMAUWrites(ctx, time.Now().UTC().AddDate(0, 0, -30))
	require.NoError(t, err)
	require.Equal(t, base+3, got,
		"exactly three new writers in-window; the reader, bot and out-of-window writer are excluded")
}

func TestMAUSignalVariantsCountTheirOwnDefinition(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	q := queries.New(db)
	since0 := time.Now().UTC().AddDate(0, 0, -30)
	baseAPI, err := q.AccessMAUApiActivity(ctx, since0)
	require.NoError(t, err)
	baseSignups, err := q.AccessMAUSignups(ctx, since0)
	require.NoError(t, err)
	baseWrites, err := q.AccessMAUWrites(ctx, since0)
	require.NoError(t, err)

	insertUser := func(name string, lastCall, created time.Time) {
		id := uuid.Must(uuid.NewV4())
		_, err := db.Exec(ctx, `INSERT INTO users
			(id, name, password_hash, email, api_key, last_api_call, created_at, updated_at)
			VALUES ($1, $2, 'x', $3, $4, $5, $6, $6)`,
			id, name, name+"@example.test", uuid.Must(uuid.NewV4()).String(),
			lastCall, created)
		require.NoError(t, err)
	}

	now := time.Now().UTC()
	old := now.AddDate(0, 0, -40)
	// One recent API caller with an old signup; one fresh signup with an old API call.
	insertUser("signal-api", now, old)
	insertUser("signal-signup", old, now)
	// A fresh writer whose only fresh signal is a write, counted by `writes` only.
	writer := uuid.Must(uuid.NewV4())
	_, err = db.Exec(ctx, `INSERT INTO users
		(id, name, password_hash, email, api_key, last_api_call, created_at, updated_at)
		VALUES ($1, $2, 'x', $3, $4, $5, $5, $5)`,
		writer, "signal-writer", "signal-writer@example.test", uuid.Must(uuid.NewV4()).String(), old)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO edits
		(id, user_id, operation, target_type, status, created_at, updated_at)
		VALUES ($1, $2, 'UPDATE', 'performer', 'PENDING', $3, $3)`,
		uuid.Must(uuid.NewV4()), writer, now)
	require.NoError(t, err)

	since := now.AddDate(0, 0, -30)
	api, err := q.AccessMAUApiActivity(ctx, since)
	require.NoError(t, err)
	require.Equal(t, baseAPI+1, api, "exactly one new user has last_api_call in-window")

	signups, err := q.AccessMAUSignups(ctx, since)
	require.NoError(t, err)
	require.Equal(t, baseSignups+1, signups, "exactly one new user was created in-window")

	writes, err := q.AccessMAUWrites(ctx, since)
	require.NoError(t, err)
	require.Equal(t, baseWrites+1, writes, "exactly one new user has a write in-window")
}
