//go:build integration

package api_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
)

// MIGRATION 111, ASSERTED THROUGH THE MIGRATOR THAT ACTUALLY RUNS IT.
//
// The obvious verification is worthless and it nearly fooled me. I applied 111 by hand with
// psql into `stash-box-test` and got five convincing "constraint rejected this" results --
// which were really just `relation "instance_theme" does not exist`, because that database
// has ZERO tables. Integration tests build their schema through
// internal/database.Initialize, which embeds migrations/postgres/*.sql and runs it with
// golang-migrate.
//
// So this follows the precedent in changelog_index_migration_test.go: testutil.DB(), behind
// the integration build tag.
//
// It exists for the reason that file states. Every constraint below is a CHECK, and a
// migration that ships without an assertion is one a refactor can drop silently -- the
// table would still be there, still queryable, and no longer protecting anything.

// MIGRATION: 111_instance_theme
func TestInstanceThemeTableExistsWithItsInvariants(t *testing.T) {
	ctx := context.Background()
	pool := testutil.DB()

	t.Run("the table exists", func(t *testing.T) {
		var exists bool
		require.NoError(t, pool.QueryRow(ctx, `
			SELECT EXISTS (
				SELECT 1 FROM information_schema.tables
				WHERE table_schema = 'public' AND table_name = 'instance_theme'
			)`).Scan(&exists))
		assert.True(t, exists, "migration 111 must create instance_theme")
	})

	t.Run("version must be positive", func(t *testing.T) {
		_, err := pool.Exec(ctx,
			`INSERT INTO instance_theme (version, name) VALUES (0, 'x')`)
		assert.Error(t, err, "version 0 must be rejected")
	})

	t.Run("g_max is bounded to [0,1]", func(t *testing.T) {
		_, err := pool.Exec(ctx, `
			INSERT INTO instance_theme (version, name, g_max) VALUES (9201, 'x', 1.5)`)
		assert.Error(t, err, "g_max above 1 must be rejected")

		_, err = pool.Exec(ctx, `
			INSERT INTO instance_theme (version, name, g_max) VALUES (9202, 'x', -0.1)`)
		assert.Error(t, err, "negative g_max must be rejected")
	})

	// The one that matters most. A step larger than the cap could move one axis by the full
	// strength of the pull in a single delegated change, which is precisely the unbounded
	// shift SPEC 7.25.5's guard 1 exists to prevent -- so it is a real invariant and this
	// is the row that proves it fires.
	t.Run("max_step may not exceed g_max", func(t *testing.T) {
		_, err := pool.Exec(ctx, `
			INSERT INTO instance_theme (version, name, g_max, max_step)
			VALUES (9203, 'x', 0.2, 0.5)`)
		assert.Error(t, err,
			"a step of 0.5 under a cap of 0.2 must be rejected")
	})

	t.Run("vector must be a JSON object", func(t *testing.T) {
		_, err := pool.Exec(ctx, `
			INSERT INTO instance_theme (version, name, vector)
			VALUES (9204, 'x', '[1,2]'::jsonb)`)
		assert.Error(t, err, "an array is not a taste-key map")
	})

	t.Run("versions are unique", func(t *testing.T) {
		_, err := pool.Exec(ctx, `INSERT INTO instance_theme (version, name) VALUES (9205, 'a')`)
		require.NoError(t, err, "the first row at a version must succeed")
		_, err = pool.Exec(ctx, `INSERT INTO instance_theme (version, name) VALUES (9205, 'b')`)
		assert.Error(t, err, "a second row at the same version must be rejected")
	})

	// A valid row, so the rejects above are not passing because everything is broken.
	t.Run("a valid row round-trips its vector", func(t *testing.T) {
		_, err := pool.Exec(ctx, `
			INSERT INTO instance_theme (version, name, description, vector, g_max, max_step)
			VALUES (9210, 'the default', 'a starter theme',
			        '{"tag:example": 0.4}'::jsonb, 0.5, 0.1)`)
		require.NoError(t, err, "a valid theme row must be accepted")

		var name, desc string
		var gMax, maxStep float64
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT name, description, g_max, max_step FROM instance_theme WHERE version = 9210`,
		).Scan(&name, &desc, &gMax, &maxStep))
		assert.Equal(t, "the default", name)
		assert.Equal(t, "a starter theme", desc)
		assert.InDelta(t, 0.5, gMax, 1e-9)
		assert.InDelta(t, 0.1, maxStep, 1e-9)

		// The vector is the gravity vector: one weight per taste key, reusing the key
		// space elo.taste already defines. This asserts it round-trips AS that shape,
		// which is the part a future column type change would break.
		var weight float64
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT (vector->>'tag:example')::float FROM instance_theme WHERE version = 9210`,
		).Scan(&weight))
		assert.InDelta(t, 0.4, weight, 1e-9,
			"the vector must round-trip as taste-key -> weight")
	})

	// An instance's theme must survive the account that authored it: an operator account
	// is deletable, and the theme is the instance's, not the author's.
	t.Run("created_by is SET NULL on author deletion, not CASCADE", func(t *testing.T) {
		// Follows the established pattern in the other integration tests
		// (award/tiers_integration_test.go and three others): a UUIDv7 primary key
		// supplied by the caller, because users.id has NO default -- `INSERT INTO users
		// (name) VALUES (...)` fails with a not-null violation on id.
		id := uuid.Must(uuid.NewV7())
		_, err := pool.Exec(ctx,
			`INSERT INTO users (id, name, password_hash, email, api_key,
			                    last_api_call, created_at, updated_at)
			 VALUES ($1, $2, 'x', $3, $4, now(), now(), now())`,
			id, "theme-author-"+id.String(), id.String()+"@example.org", "k-"+id.String())
		require.NoError(t, err)

		_, err = pool.Exec(ctx,
			`INSERT INTO instance_theme (version, name, created_by) VALUES (9211, 't', $1)`, id)
		require.NoError(t, err)

		_, err = pool.Exec(ctx, `DELETE FROM users WHERE id = $1`, id)
		require.NoError(t, err)

		var author *uuid.UUID
		require.NoError(t, pool.QueryRow(ctx,
			`SELECT created_by FROM instance_theme WHERE version = 9211`).Scan(&author))
		assert.Nil(t, author,
			"created_by must be cleared to NULL rather than taking the theme with it")
	})
}
