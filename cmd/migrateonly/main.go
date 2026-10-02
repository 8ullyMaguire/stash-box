//go:build migrateonly

// A one-shot helper that builds the integration-test database through the APP's own migrator.
//
// WHY THIS FILE EXISTS. The test harness points at a database that must already be migrated, and the app
// runs golang-migrate itself at startup. Building that database by piping the .up.sql files through psql
// LOOKS equivalent and is not: golang-migrate records each version in `schema_migrations`, and a psql-built
// database has no such record. The next test binary then starts the app's migrator against an
// already-current schema, so it replays every migration and dies on the first constraint it trips —
// `constraint "performer_images_performer..." already exists`, `relation "authored_quests" does not exist`.
// Those read like broken migrations and are entirely an artefact of how the database was built.
//
// So the database is built the one way that produces a correct `schema_migrations`: by golang-migrate, via
// the app's own `database.Initialize`, which is exactly what the running binary calls.
//
// Under the `migrateonly` build tag so it never compiles into the real binary or the normal test run, and so
// it cannot collide with the real `cmd/stash-box` main package.

package main

import (
	"fmt"
	"os"

	"github.com/stashapp/stash-box/internal/database"
)

func main() {
	dsn := os.Getenv("POSTGRES_DB")
	if dsn == "" {
		fmt.Fprintln(os.Stderr, "POSTGRES_DB is not set")
		os.Exit(1)
	}

	// Initialize runs the migrations and returns a pool. Closing it is all the cleanup needed here.
	pool := database.Initialize(dsn)
	if pool == nil {
		fmt.Fprintln(os.Stderr, "Initialize returned no pool")
		os.Exit(1)
	}
	pool.Close()

	fmt.Println("migrateonly: test database built through golang-migrate")
}