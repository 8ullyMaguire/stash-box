//go:build integration

package api_test

// Support file for the mutation gates. See public_access_mutation_gate_test.go for why the gates exist.
//
// WHY THE CHILD MUST NOT SHARE THE PARENT'S DATABASE -- the thing that made the first version of this file
// break the suite in a way that looked nothing like a mutation gate.
//
// `dbtest.runTests` does, for EVERY test binary that uses it:
//
//     pgDropAll(conn)                        // drop every table
//     db = database.Initialize(connString)  // recreate the schema
//     factory = service.NewFactory(db, nil)
//
// and `teardownPostgres` drops everything again on the way out. `POSTGRES_DB` names ONE database and the
// whole suite shares it.
//
// So a gate that shells out to `go test` starts a SECOND binary against the SAME database, which drops and
// recreates the schema underneath the parent process that is still running its tests. The visible symptom was
// eight unrelated quest tests failing with `relation "performers" does not exist` -- a fixture error in files
// nobody had touched, caused by a gate three files away. The api package passed with my test files removed,
// which is how the cause was pinned.
//
// THE FIX: the child gets its OWN database. `POSTGRES_DB` is rewritten to a distinct name before the child
// starts, so `pgDropAll` hits that database instead of the suite's. `database.Initialize` inside the child
// creates it, so nothing has to exist beforehand, and the child's own teardown drops it.
//
// Credentials are handled by REWRITING THE DSN NAME ONLY. The value is read from the environment, passed to
// the child, and never logged or written to disk by this file.

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"
)

// childDatabaseName is distinct per process, so two gates in the same suite cannot drop each other's database,
// and the parent PID keeps concurrent `go test ./...` invocations from colliding.
func childDatabaseName() string {
	return "stash-box-mutgate-" + strconv.Itoa(os.Getpid())
}

// mutateInPackage rewrites a source file, runs one named test in a subprocess, restores the file, and asserts
// the test FAILED. `path` is relative to `internal/api`, so `../service/scene/query.go` reaches a file in a
// neighbouring package -- which is required here, because the guard under test lives in the service package
// while the test that detects it lives in the api package.
// The trailing package argument is the PACKAGE THE CHILD BUILDS, and it is a parameter rather than a
// constant because the mutations do not all live in this package: the panic guard is in
// `../service/scene/query.go`, and building only `.` would not compile the mutated file, so the gate
// would pass without ever exercising the change. `./api/` is what links both cases.
func mutateInPackage(t *testing.T, path, old, replacement, testName, childPkg string) {
	t.Helper()

	// `path` is relative to THIS package (internal/api), so a resolver here is just its own file name
	// and the neighbouring service package is `../service/scene/...`. Joining a fixed `..` unconditionally
	// sent same-package paths up one level too far, to internal/.
	abs, err := filepath.Abs(path)
	require.NoError(t, err, "resolving %s", path)

	original, err := os.ReadFile(abs)
	require.NoError(t, err, "reading %s", path)

	contents := string(original)
	require.Contains(t, contents, old,
		"THE GATE IS BROKEN, not the code: the text this gate rewrites is not in %s any more. The guard was "+
			"renamed, moved, or deleted -- exactly the event a gate exists to notice, so it is reported as a "+
			"failure rather than skipped.", path)
	require.NotEqual(t, old, replacement, "a gate whose replacement equals its target guards nothing")

	// Restored unconditionally as well as eagerly below, so a mid-function failure still leaves the tree
	// clean. A gate that can leave a mutated source file behind would break every later run of the suite.
	t.Cleanup(func() {
		if err := os.WriteFile(abs, original, 0o644); err != nil {
			t.Errorf("RESTORING %s FAILED -- the working tree is left mutated: %v", path, err)
		}
	})

	require.NoError(t, os.WriteFile(abs, []byte(strings.Replace(contents, old, replacement, 1)), 0o644),
		"applying the mutation")

	out, runErr := runOneTest(t, testName, childPkg)

	require.NoError(t, os.WriteFile(abs, original, 0o644), "restoring %s before asserting", path)

	require.Error(t, runErr,
		"THE GATE DID NOT FIRE: %s was mutated to the naive form and %s still PASSED. That means the test "+
			"does not detect the bug it claims to cover, so it is decoration. Read the output below.", path, testName)

	if out != "" {
		t.Logf("output with the guard removed:\n%s", out)
	}
}

// runOneTest runs one named test in this package as a subprocess and returns its combined output and error.
//
// A SUBPROCESS, because the meaningful assertion is "a DIFFERENT test goes red", and a test cannot observe its
// own failure.
//
// `-count=1` IS LOAD-BEARING. Without it the Go test cache returns the previous UNMODIFIED pass, the mutated
// code is never executed, and the gate is green for the wrong reason -- the ordinary way a mutation gate
// becomes decoration while still reading as a pass.
//
// `./api/` rather than `.` because a mutation in `../service/scene/query.go` still has to be COMPILED for the
// api test binary to link it. Building only `.` would not include the mutated package, and the gate would pass
// without ever exercising the change.
func runOneTest(t *testing.T, name, childPkg string) (string, error) {
	t.Helper()

	// THE CHILD GETS ITS OWN DATABASE, CREATED HERE, because neither sharing nor naming-and-hoping works.
	//
	// Sharing it is out: `initPostgres` begins with `pgDropAll`, which destroys the parent's schema mid-suite,
	// then repopulates a FRESH set of users. The parent's `userDB` pointers were captured in its TestMain
	// before the gate ran, so a later parent test then fails with
	// `edits_user_id_fkey` (SQLSTATE 23503) -- a symptom that looks like a fixture bug and is actually a
	// mutation gate deleting the database underneath the suite.
	//
	// Naming a database the child has not created is also out: `pgDropAll` CONNECTS to the named database
	// before dropping, so the child panics with "failed to connect to database=stash-box-mutgate-<pid>" and
	// never runs the test -- a gate that goes green while executing nothing.
	//
	// So the database is CREATED from the parent's own pool first, which is a single statement against a
	// connection that is known to exist. `CREATE DATABASE` cannot run inside a transaction or be parameterised,
	// so the identifier is quoted rather than bound -- the name is derived from `os.Getpid()` and is never
	// anything else, and it is validated here rather than trusted.
	childDB := childDatabaseName()
	requireValidIdentifier(t, childDB)
	dropChildDatabase(t, os.Getenv("POSTGRES_DB"), childDB)

	childDSN := withDatabaseName(os.Getenv("POSTGRES_DB"), childDB)
	createChildDatabase(t, os.Getenv("POSTGRES_DB"), childDB)

	// The child drops its own database on exit, which is safe because it is the child's alone.
	rewritten := append(os.Environ(),
		"POSTGRES_DB="+childDSN,
	)

	// The child runs with the working directory set to `internal/`, NOT the current one. `go test` gives a test
	// binary the directory of its own package, so a relative "./api" would resolve to internal/api/api and the
	// child would die with "directory not found" -- a gate failing for a reason unrelated to the guard, which
	// is the same class of dishonesty as accepting a compile failure as a firing gate.
	// POSTGRES_NODROP=1 stops the child's `teardownPostgres` from running `pgDropAll`, which would
	// otherwise destroy the schema the parent process is still testing against.
	rewritten = append(rewritten, "POSTGRES_NODROP=1")

	cmd := exec.Command("go", "test", "-tags=integration", "-count=1", "-run", "^"+name+"$", childPkg)
	cmd.Dir = ".."
	cmd.Env = rewritten

	out, err := cmd.CombinedOutput()

	summary := strings.TrimSpace(string(out))
	if len(summary) > 4000 {
		summary = summary[len(summary)-4000:]
	}

	// TWO FAILURE MODES THAT ARE NOT A FIRING GATE, and both look like one from the exit code alone.
	//
	// A COMPILE failure proves nothing: the gate would pass without ever exercising the guard.
	require.NotContains(t, summary, "build failed",
		"THE GATE CANNOT BE JUDGED: the mutated tree does not compile, so this proves nothing about the guard. "+
			"The mutation must leave the package BUILDING -- only the behaviour should change.")
	//
	// `setup failed` means TestMain PANICKED, and this package's TestMain panics when it cannot populate the
	// database. A child pointed at a brand-new empty database fails exactly that way -- so it "fails" for a
	// fixture reason while the mutation is never executed at all. That is the dishonest gate: green, and
	// testing nothing. Rejecting it here is what makes the other exit code mean something.
	require.NotContains(t, summary, "setup failed",
		"THE GATE CANNOT BE JUDGED: the child failed in TestMain -- usually its database could not be reached "+
			"or populated -- so the mutated code never ran and this exit code says nothing about the guard.")
	// A child that panics in TestMain has still not run the test, so its exit code must not be read as a
	// firing gate. This is the check that makes the gate honest: the TARGETED test has to appear as having
	// FAILED, not merely the process having exited non-zero.
	require.Regexp(t, `(?m)^\s*--- FAIL: `+regexp.QuoteMeta(name)+`\b`,
		"THE GATE DID NOT FIRE: "+summary+"\n"+
			"The child exited non-zero without the targeted test failing, so it died before reaching it. That "+
			"is a false pass: a gate that cannot tell a real failure from a broken fixture is decoration.")

	return summary, err
}

// withDatabaseName returns the connection string pointed at a DIFFERENT database.
//
// THE DSN IS NOT A URL. The suite sets `POSTGRES_DB` to a PREFIX:
//
//	postgres:<password>@127.0.0.1:5436/stash-box-test?sslmode=disable
//
// which `dbtest.initPostgres` completes into a URL by prefixing "postgres://". An earlier version of this
// function looked for a URL path, found nothing after the host, and produced a bare "/<name>"; pgx then fell
// back to the local unix socket and the OS user, and the failure read `database "alva` -- the OS username
// truncated. The prefix form is simpler than a URL: the database name is the segment after the LAST "/" that
// precedes any "?", and everything else is carried through untouched.
//
// Credentials live in the value passed in here. It is read from the environment and handed to pgx; it is
// never logged, printed, or written to disk by this file.
func withDatabaseName(dsn, name string) string {
	base, suffix := dsn, ""
	if i := strings.Index(dsn, "?"); i != -1 {
		base, suffix = dsn[:i], dsn[i:]
	}

	slash := strings.LastIndex(base, "/")
	if slash == -1 {
		return base + "/" + name + suffix
	}
	return base[:slash+1] + name + suffix
}

// requireValidIdentifier checks a database name before it is interpolated into SQL.
//
// `CREATE DATABASE` and `DROP DATABASE` cannot take a bind parameter, so the identifier has to be quoted.
// This refuses anything that is not a plain lowercase identifier, so quoting is not the only thing standing
// between a name and an injection. The name is built from `os.Getpid()` and nothing else; this is belt and
// braces, and the failure message says where the name came from.
func requireValidIdentifier(t *testing.T, name string) {
	t.Helper()
	for _, r := range name {
		isLower := r >= 'a' && r <= 'z'
		isDigit := r >= '0' && r <= '9'
		if !isLower && !isDigit && r != '-' && r != '_' {
			t.Fatalf("refusing to use %q as a database name: only lowercase letters, digits, dash and "+
				"underscore are allowed. The name is derived from os.Getpid() and should never get here.", name)
		}
	}
}

// dropChildDatabase removes a leftover child database from a previous run.
//
// A gate that crashed leaves its database behind, and the next run then fails on "database already exists".
// Dropping first makes each run independent of the last. It connects to the SUITE's database, because
// `DROP DATABASE` cannot run from inside the database being dropped.
func dropChildDatabase(t *testing.T, suiteDSN, childDB string) {
	t.Helper()

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, adminDSN(suiteDSN))
	require.NoError(t, err, "connecting to the suite database to clean up %s", childDB)
	defer func() { _ = conn.Close(ctx) }()

	_, err = conn.Exec(ctx, `DROP DATABASE IF EXISTS "`+childDB+`"`)
	require.NoError(t, err, "dropping a leftover %s", childDB)
}

// createChildDatabase creates the database the child will use.
//
// Connects to the SUITE's database because `CREATE DATABASE` cannot run inside a transaction block. The
// schema is created by the child's own `database.Initialize`, so nothing is migrated here.
func createChildDatabase(t *testing.T, suiteDSN, childDB string) {
	t.Helper()

	ctx := context.Background()
	conn, err := pgx.Connect(ctx, adminDSN(suiteDSN))
	require.NoError(t, err, "connecting to the suite database to create %s", childDB)
	defer func() { _ = conn.Close(ctx) }()

	_, err = conn.Exec(ctx, `CREATE DATABASE "`+childDB+`"`)
	require.NoError(t, err, "creating %s for the mutation gate child", childDB)
}

// adminDSN points a connection at the `postgres` database itself.
//
// Needed because `DROP DATABASE` and `CREATE DATABASE` cannot run from inside the database they name. The
// credentials come from the suite's own DSN and are only ever passed to pgx -- never logged, never written to
// disk by this file.
func adminDSN(dsn string) string {
	return "postgres://" + withDatabaseName(dsn, "postgres")
}

// suiteURL completes the suite's DSN prefix into the URL form pgx wants.
//
// THE SUITE'S OWN INITIALIZER DOES THIS, which is why the value works there and did not work here:
//
//	conn, err := pgxpool.New(context.TODO(), "postgres://"+connString)
//
// Handed the raw prefix, pgx does not fail loudly -- it falls back to the local unix socket and the OS user,
// and the error comes back as `database "alvaro" does not exist`, naming the OPERATING SYSTEM account. That
// is a genuinely confusing failure and it cost a full debugging cycle to read as a credentials problem when
// it was a missing "postgres://".
//
// Prefixed here only for pgx calls made from THIS file. The child still receives the bare prefix, because
// `initPostgres` adds the scheme itself and prefixing twice would not parse.
func suiteURL(dsn string) string {
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		return dsn
	}
	return "postgres://" + dsn
}
