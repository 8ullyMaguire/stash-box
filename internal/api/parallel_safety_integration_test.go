//go:build integration

package api_test

// WHY THIS TEST EXISTS. `go test ./...` runs packages in PARALLEL, and `TestWithDatabase` has every test
// binary start with `pgDropAll`. `POSTGRES_DB` names ONE database, so packages destroy each other's schema
// continuously. Measured, without `-p 1`:
//
//	panic: ERROR: relation "performer_urls" does not exist (SQLSTATE 42P01)
//	path: ["queryExistingPerformer","performers"]
//
// and then EVERY database-touching package reports FAIL, for a reason unrelated to any of them.
//
// `-p 1` fixes it. The skill has said so for a while, but an instruction in a document is not an
// enforcement, and the cost of forgetting it is a wall of unrelated SQL errors that reads like a migration
// problem. This turns it into ONE failure naming the cause.
//
// IT LIVES HERE, not in `internal/database/testutil`, for the same reason the harness cannot consume itself:
// `testutil` has no `TestMain` of its own, so `db` is nil there and every test in that package silently
// exercises nothing -- the failure mode this whole feature keeps running into. `internal/api` has a real
// `TestMain` (`dbtest.TestWithDatabase`), so the schema is genuinely migrated and the probe is meaningful.
//
// THE REAL FIX IS NOT HERE. Patching `initPostgres` to namespace a database per package would remove the race
// entirely, but it touches the harness every test in the repo depends on, and the baseline comparison
// (`git worktree add /tmp/base-wt HEAD`, run against the same harness) needs both sides to agree on the
// namespace simultaneously. That belongs in its own change, not inside unrelated work. What IS fixed here is
// the part that produced INDISTINGUISHABLE failures -- a mutation gate reporting green or red for the wrong
// reason -- which `testutil.IsolatedChildEnv` handles by giving each gate child its own database.
//
// IF THE HARNESS EVER NAMESPACES DATABASES PER PACKAGE, DELETE THIS FILE: the race it reports cannot occur.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
)

func TestTheTestDatabaseHasItsSchema(t *testing.T) {
	require.NotNil(t, testutil.DB(),
		"the test pool is nil, which means TestMain did not run -- every test in this binary would silently "+
			"exercise nothing")

	// A table migration 01 creates, which both the api and service tests use, and which this binary's own
	// `database.Initialize` just recreated. Its absence means a sibling package ran `pgDropAll` on it.
	const probe = "performer_urls"

	var count int
	err := testutil.DB().QueryRow(context.Background(),
		"select count(*) from information_schema.tables where table_name = $1", probe).Scan(&count)

	require.NoError(t, err, "querying information_schema for %s", probe)
	require.NotZero(t, count,
		"THE SCHEMA IS GONE: the table %s does not exist.\n"+
			"  Cause: `go test ./...` runs packages in PARALLEL and every test binary calls `pgDropAll` at "+
			"startup against the single database named by POSTGRES_DB, so a sibling package dropped it.\n"+
			"  Fix:   run the suite with `-p 1`, or one package at a time.\n"+
			"  NOT a migration problem and NOT a missing table: it is created by migration 01, and this binary "+
			"recreated the schema itself moments ago.", probe)
}

func TestMigrationsActuallyRan(t *testing.T) {
	// Without this, a suite that never migrated fails every test identically and the cause is invisible.
	// MAX over a bigint column, cast to text. Writing `coalesce(max(version), 'none')` puts a TEXT literal
	// into a bigint expression and fails with `invalid input syntax for type bigint: "none"` -- an error that
	// names the coalesce rather than the real problem, which is that the table is EMPTY. Ask for the count,
	// which is an integer either way and cannot mismatch its own type.
	var applied int
	err := testutil.DB().QueryRow(context.Background(),
		"select count(*) from schema_migrations").Scan(&applied)

	require.NoError(t, err, "the migration table is unreadable, so migrations have not run against this "+
		"database and no test result in this binary would mean anything")
	require.NotZero(t, applied,
		"no migration has been applied to this database, so every test would fail for the same uninformative "+
			"reason. Build it through the app's own migrator (database.Initialize), not by piping *.up.sql "+
			"through psql -- golang-migrate records each version in schema_migrations and psql does not.")
}

func TestNoStrayGateDatabasesAreLeftBehind(t *testing.T) {
	// `testutil.IsolatedChildEnv` creates a database per mutation-gate child and drops it in a `t.Cleanup`.
	// A gate killed before its cleanup -- a panic, a `t.Fatalf` -- leaves one behind, and they accumulate
	// silently across runs.
	rows, err := testutil.DB().Query(context.Background(),
		"select datname from pg_database where datname like $1", "stash-box-gate-%")
	require.NoError(t, err, "listing databases")
	defer rows.Close()

	var strays []string
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name), "scanning a database name")
		strays = append(strays, name)
	}
	require.NoError(t, rows.Err(), "iterating databases")

	require.Empty(t, strays,
		"stale mutation-gate databases were left behind, so a gate was killed before its cleanup ran. They "+
			"are harmless but they accumulate: %v", strays)
}
