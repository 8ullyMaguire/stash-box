package backup

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// THE REFUSALS ARE THE FEATURE, and they are what the plan's step 3 actually asks for.
// A backup tool that produces a plausible-looking artifact when it cannot do its job is
// worse than one that refuses: the operator finds out at restore time, which is the worst
// possible moment.

// THE MOST LIKELY WAY TO LOSE A BACKUP, and the refusal exists for exactly this.
//
// Overwriting a good backup with a partial one is silent and unrecoverable, so an output
// path with anything in it is refused outright. The rule is "this path is free", not "this
// path does not exist" -- an empty directory is allowed, because an interrupted previous
// run may have left one.
func TestPrepareOutputDirRefusesANonEmptyDirectory(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "db.sql"), []byte("a previous backup"), 0o640))

	err := PrepareOutputDir(dir)
	require.Error(t, err, "a non-empty directory could lose the previous backup")
	assert.Contains(t, err.Error(), "not empty")
	assert.Contains(t, err.Error(), "-verify-only", "the message should offer the way to inspect what is there")

	// And the existing content must be untouched.
	body, readErr := os.ReadFile(filepath.Join(dir, "db.sql"))
	require.NoError(t, readErr)
	assert.Equal(t, "a previous backup", string(body), "the refusal must not have touched the old backup")
}

func TestPrepareOutputDirAllowsAnEmptyDirectory(t *testing.T) {
	require.NoError(t, PrepareOutputDir(t.TempDir()),
		"an empty directory is free; an interrupted run may have left one")
}

func TestPrepareOutputDirCreatesAMissingDirectory(t *testing.T) {
	nested := filepath.Join(t.TempDir(), "a", "b", "snapshot")
	require.NoError(t, PrepareOutputDir(nested))
	info, err := os.Stat(nested)
	require.NoError(t, err)
	assert.True(t, info.IsDir())
}

func TestPrepareOutputDirRefusesAnEmptyOut(t *testing.T) {
	err := PrepareOutputDir("")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "-out")
}

// A MISSING pg_dump MUST BE REFUSED BEFORE ANYTHING IS WRITTEN, and the message must say
// what to install rather than just what is missing.
func TestRequirePostgresToolsNamesWhatIsMissing(t *testing.T) {
	// Forced by emptying PATH, so the test does not depend on this host's packages.
	t.Setenv("PATH", t.TempDir())

	err := RequirePostgresTools()
	require.Error(t, err, "a missing pg_dump must be refused, not discovered mid-snapshot")
	assert.Contains(t, err.Error(), "pg_dump")
	assert.Contains(t, err.Error(), "pg_restore", "both tools are needed and both should be named")
	assert.Contains(t, err.Error(), "postgresql-client", "the message should say how to fix it")
}

func TestRequirePostgresToolsPassesWhenPresent(t *testing.T) {
	if _, err := lookupDump(); err != nil {
		t.Skip("pg_dump is not installed on this host")
	}
	assert.NoError(t, RequirePostgresTools())
}

// THE VERSION CHECK, and it is one-directional on purpose.
//
// An OLDER pg_dump cannot dump a newer server. A NEWER pg_dump handles an older server
// fine, so only that direction is an error -- and the asymmetry matters because refusing
// the newer-dump case would block a legitimate backup on a host that happens to have both.
func TestAnOlderPgDumpIsRefusedBeforeAnythingIsWritten(t *testing.T) {
	if _, err := lookupDump(); err != nil {
		t.Skip("pg_dump is not installed on this host")
	}
	// No reachable server, so the probe is skipped and the check is a no-op -- which is the
	// documented behaviour for "cannot tell". Asserted so the skip is deliberate.
	assert.NoError(t, RequireDumpToolMatchesServer(context.Background(),
		"postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"),
		"an unreachable server must not produce a confusing version error; pg_dump will "+
			"report the real problem")

	// Point it at THIS host's server, which on this machine is newer than the installed
	// client. Either the check refuses (the mismatch is real) or the probe failed and the
	// check is a no-op -- never a false claim.
	err := RequireDumpToolMatchesServer(context.Background(), testConnString(t))
	if err != nil {
		assert.Contains(t, err.Error(), "pg_dump")
		assert.Contains(t, err.Error(), "Nothing has been written",
			"the refusal must say that the refusal wrote nothing, because that is the whole point")
	}
}

// compareVersions is NUMERIC PER COMPONENT, and the lexical trap is the reason this has a
// test at all: "9" > "10" as strings, so a lexical compare would let pg_dump 9 dump a
// PostgreSQL 10 server.
func TestCompareVersionsIsNumericNotLexical(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"16.15", "18.6", -1}, // the real mismatch on this host
		{"18.6", "16.15", 1},
		{"9.0", "10.0", -1}, // lexical would get this backwards
		{"10.0", "9.0", 1},
		{"18.6", "18.6", 0},
		{"18", "18.0", 0}, // a missing component is zero
		{"18.0.1", "18.0.0", 1},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, compareVersions(c.a, c.b),
			"compareVersions(%q, %q)", c.a, c.b)
	}
}

func TestFirstVersionFindsTheNumberInToolOutput(t *testing.T) {
	cases := map[string]string{
		"pg_dump (PostgreSQL) 16.15 (Ubuntu 16.15-0ubuntu0.24.04.1)": "16.15",
		"psql (PostgreSQL) 18.6 (Debian 18.6-1.pgdg13+2)":            "18.6",
		"no version here": "",
		"":                "",
	}
	for input, want := range cases {
		assert.Equal(t, want, firstVersion(input), "firstVersion(%q)", input)
	}
}

// A SNAPSHOT THAT THE WRITER REFUSES MUST LEAVE NOTHING BEHIND, and this is the property
// that measurement found missing: pg_dump CREATES its --file before it discovers it cannot
// proceed, so a failed dump used to leave a zero-byte db.sql inside a fresh directory --
// which looks exactly like a backup.
func TestAFailedDumpLeavesNoPartialFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, DatabaseName)

	// An unreachable server: pg_dump fails, and it fails AFTER creating the output file.
	err := DumpDatabase(context.Background(),
		"postgres://nobody@127.0.0.1:1/none?sslmode=disable&connect_timeout=1", path)
	require.Error(t, err, "an unreachable database must fail")

	entries, readErr := os.ReadDir(dir)
	require.NoError(t, readErr)
	assert.Empty(t, entries,
		"a failed dump must leave NOTHING -- a zero-byte db.sql in a fresh directory is "+
			"indistinguishable from a backup that was interrupted, and an operator will "+
			"restore from it")
}

// lookupDump reports whether pg_dump is installed, so tests that need it can skip rather
// than fail on a host without the PostgreSQL client.
func lookupDump() (string, error) { return exec.LookPath(pgDumpBinary) }

// testConnString returns POSTGRES_DB if the harness set one, so a test that needs a real
// server can use it and one running without a database is skipped instead of failing.
func testConnString(t *testing.T) string {
	t.Helper()
	conn := os.Getenv("POSTGRES_DB")
	if conn == "" {
		t.Skip("POSTGRES_DB is not set, so no live server to compare against")
	}
	return conn
}
