//go:build integration

package testutil

// Isolation for MUTATION GATE child test binaries. See IsolatedChildEnv below for why it exists.

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
)

// IsolatedChildEnv returns an environment for a MUTATION GATE's child `go test` binary, pointed at a
// throwaway database that is created and dropped around it.
//
// WHY THIS EXISTS. Every stash-box test binary begins with
//
//	pgDropAll(conn)                        // drop every table
//	db = database.Initialize(connString)  // recreate schema, repopulate users
//
// so a child test binary and the suite share a fate whenever they share a database. Three distinct
// false failures came from that in one session -- a gate package running concurrently with the api package
// wiped the schema underneath it, and `TestTheRequiredCommentGuardCanBeMadeToFail`,
// `TestEveryScoredColumnIsDistinguishable` and `TestAnUndatedSceneIsRefusedWhenTheFlagRequiresOne` all failed
// for reasons that had nothing to do with any of them. `POSTGRES_NODROP` is not a fix: it suppresses only the
// TEARDOWN, while the startup drop still runs.
//
// WHY A SEPARATE DATABASE MUST BE CREATED HERE. Naming a database that does not exist is not enough --
// `pgDropAll` CONNECTS to the database it is about to empty, so an uncreated name panics in TestMain with
// "failed to connect to database=..." and the child never runs a single test. A gate that reads that
// non-zero exit as "the gate fired" is green while executing nothing, which is worse than having no gate.
//
// THE DSN IS A PREFIX, NOT A URL. `POSTGRES_DB` is `postgres:<password>@host:port/db?params` and the suite
// completes it into a URL by prefixing "postgres://". Appending "/"+name puts the name AFTER the query
// string; handing the bare prefix to pgx does not fail loudly but falls back to the local unix socket and
// the OS user, and the error then names the OPERATING SYSTEM ACCOUNT.
//
// Credentials are never logged, printed, or written to disk by this function: the value is read from the
// environment and passed straight to pgx.
func IsolatedChildEnv(ctx context.Context, t testing.TB) []string {
	t.Helper()

	suiteDSN := os.Getenv("POSTGRES_DB")
	if suiteDSN == "" {
		suiteDSN = defaultTestDB
	}

	child := fmt.Sprintf("stash-box-gate-%d-%d", os.Getpid(), nextChildID())
	requireSafeDBName(t, child)

	// Connect to the suite's own database: DROP/CREATE DATABASE cannot run from inside the database it names.
	conn, err := pgx.Connect(ctx, "postgres://"+withDatabaseName(suiteDSN, "postgres"))
	if err != nil {
		t.Fatalf("connecting to the suite database to prepare an isolated child database: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()

	// IF EXISTS so a previous run that was killed mid-gate does not block this one.
	_, err = conn.Exec(ctx, `DROP DATABASE IF EXISTS "`+child+`"`)
	if err != nil {
		t.Fatalf("dropping a leftover %s: %v", child, err)
	}

	_, err = conn.Exec(ctx, `CREATE DATABASE "`+child+`"`)
	if err != nil {
		t.Fatalf("creating an isolated database for a mutation gate child: %v", err)
	}

	// Dropped when the gate's own test finishes, so repeated runs do not accumulate databases. The child's own
	// teardown would do it too, but only if it ran to completion.
	t.Cleanup(func() {
		cleanupConn, cerr := pgx.Connect(ctx, "postgres://"+withDatabaseName(suiteDSN, "postgres"))
		if cerr != nil {
			t.Logf("could not connect to drop the child database %s: %v", child, cerr)
			return
		}
		defer func() { _ = cleanupConn.Close(ctx) }()
		if _, derr := cleanupConn.Exec(ctx, `DROP DATABASE IF EXISTS "`+child+`"`); derr != nil {
			t.Logf("could not drop the child database %s: %v", child, derr)
		}
	})

	return append(os.Environ(),
		"POSTGRES_DB="+withDatabaseName(suiteDSN, child),
	)
}

// requireSafeDBName refuses a name that is not a plain lowercase identifier.
//
// The name is interpolated into DDL because CREATE/DROP DATABASE take no bind parameter. It is derived from
// the PID and a counter, so this should never fire -- which is exactly why a failure here should stop the run
// rather than fall through to quoting.
func requireSafeDBName(t testing.TB, name string) {
	t.Helper()
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			continue
		}
		t.Fatalf("refusing to use %q as a database name: only lowercase letters, digits, dash and underscore "+
			"are allowed. It is built from os.Getpid() and a counter, so this should be unreachable.", name)
	}
}

// withDatabaseName points the suite's connection prefix at a DIFFERENT database.
//
// The database name is the segment after the LAST "/" that precedes any "?". Credentials, host, port and
// query parameters pass through untouched.
func withDatabaseName(dsn, name string) string {
	base, suffix := dsn, ""
	if i := strings.Index(dsn, "?"); i != -1 {
		base, suffix = dsn[:i], dsn[i:]
	}
	if slash := strings.LastIndex(base, "/"); slash != -1 {
		return base[:slash+1] + name + suffix
	}
	return base + "/" + name + suffix
}

// childCounter hands each isolated database a distinct name, so two gates in the same process cannot drop
// each other's database.
var childCounter struct {
	sync.Mutex
	n int
}

func nextChildID() int {
	childCounter.Lock()
	defer childCounter.Unlock()
	childCounter.n++
	return childCounter.n
}
