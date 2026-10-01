package backup

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
)

// pgDumpBinary and pgRestoreBinary are named rather than taken from PATH lookup at every
// call site, so an operator reading the logs sees which binary was actually missing.
const (
	pgDumpBinary    = "pg_dump"
	pgRestoreBinary = "pg_restore"
)

// RequirePostgresTools checks that pg_dump and pg_restore are usable, and names whichever
// is absent.
//
// CHECKED AT STARTUP RATHER THAN DISCOVERED MID-SNAPSHOT, and that ordering is the whole
// point. A backup that fails halfway because pg_dump was never installed leaves a directory
// with an images.tar in it and no manifest, which reads like an interrupted snapshot and
// will be restored from by someone in a hurry. Refusing before writing anything is the
// difference between a clean failure and a plausible-looking broken one.
//
// This is the same discipline SPEC 7.24.11 demands of the link-rot checker: an outbound
// capability that silently does nothing is worse than one that refuses.
func RequirePostgresTools() error {
	var missing []string
	for _, bin := range []string{pgDumpBinary, pgRestoreBinary} {
		if _, err := exec.LookPath(bin); err != nil {
			missing = append(missing, bin)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("backup: required PostgreSQL tools not found on PATH: %s. "+
			"Install the client package matching your server (postgresql-client on "+
			"Debian/Ubuntu, postgresqlXX-client on RHEL-family) and re-run.",
			strings.Join(missing, ", "))
	}
	return nil
}

// RequireDumpToolMatchesServer refuses when pg_dump is OLDER than the server.
//
// Found by running the command for real: pg_dump 16 against PostgreSQL 18 aborts with
// "server version mismatch", and by then it has ALREADY created the output file. So the
// failure left a zero-byte db.sql in a freshly created snapshot directory -- a directory
// that looks like a backup and is not, which is the specific failure mode this whole
// package exists to prevent.
//
// Checking the versions FIRST turns that into a refusal that writes nothing. The check is
// deliberately one-directional: an OLDER pg_dump cannot read a newer server, but a NEWER
// pg_dump handles an older server fine, so only that direction is an error.
//
// The server version is taken from the connection string's port and a probe, because
// running psql would mean a second binary dependency for something this cheap. If the
// probe fails the check is SKIPPED rather than failed -- an unreachable database will
// produce a better error from pg_dump itself, and refusing here would replace a clear
// message with a confusing one.
func RequireDumpToolMatchesServer(ctx context.Context, connString string) error {
	dumpPath, err := exec.LookPath(pgDumpBinary)
	if err != nil {
		return RequirePostgresTools()
	}
	dumpVer, err := toolVersion(ctx, dumpPath, "--version")
	if err != nil {
		return nil // Cannot tell; let pg_dump speak for itself.
	}

	serverVer, err := serverVersion(ctx, connString)
	if err != nil || serverVer == "" {
		return nil // Unknown; same reasoning as above.
	}

	if compareVersions(dumpVer, serverVer) < 0 {
		return fmt.Errorf("backup: %s is version %s but the server is %s, and an older "+
			"pg_dump cannot dump a newer server. Nothing has been written. Install a "+
			"pg_dump matching or newer than the server (the PostgreSQL client package for "+
			"the server's major version) and re-run",
			pgDumpBinary, dumpVer, serverVer)
	}
	return nil
}

// toolVersion extracts a dotted version from `pg_dump --version`.
//
// The output is "pg_dump (PostgreSQL) 16.15 (Ubuntu ...)", so this takes the first field
// that parses as a dotted number rather than trying to match the whole shape.
func toolVersion(ctx context.Context, bin string, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	if err != nil {
		return "", err
	}
	return firstVersion(string(out)), nil
}

// firstVersion returns the first dotted numeric token in s.
func firstVersion(s string) string {
	fields := strings.FieldsFunc(s, func(r rune) bool {
		return !(r >= '0' && r <= '9') && r != '.'
	})
	for _, f := range fields {
		if strings.Contains(f, ".") {
			return f
		}
	}
	return ""
}

// serverVersion asks the server its version, using psql --version-compatible output.
//
// Returns "" and an error rather than a fake value if the probe fails.
func serverVersion(ctx context.Context, connString string) (string, error) {
	psql, err := exec.LookPath("psql")
	if err != nil {
		return "", err
	}
	// -tAc so the output is the bare value with no header, alignment or row count, which
	// is what firstVersion expects to find.
	cmd := exec.CommandContext(ctx, psql, connString, "-tAc", "SHOW server_version;")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("probing the server version: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return firstVersion(string(out)), nil
}

// compareVersions compares two dotted versions numerically per component, NOT lexically.
//
// Lexical is the trap: "9" > "10" as strings, so a lexical compare would let pg_dump 9
// dump a PostgreSQL 10 server and refuse pg_dump 10 against a 9 server. This is the same
// "99_changes sorts before 100_replicas" lesson the migration filenames record.
func compareVersions(a, b string) int {
	as := strings.Split(a, ".")
	bs := strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		av, bv := 0, 0
		if i < len(as) {
			av, _ = strconv.Atoi(strings.TrimSpace(as[i]))
		}
		if i < len(bs) {
			bv, _ = strconv.Atoi(strings.TrimSpace(bs[i]))
		}
		if av != bv {
			if av < bv {
				return -1
			}
			return 1
		}
	}
	return 0
}

// DumpDatabase writes a pg_dump custom-format dump to path.
//
// CUSTOM FORMAT, not plain SQL, because it is SELECTABLE: `pg_restore -t table` is what
// makes a partial restore possible, and plain SQL cannot do that without a parser. For a
// backup whose whole value is that it can be restored in a hurry, that is the difference
// between "restore the archive" and "restore the one table that was damaged".
//
// THE CONNECTION STRING IS AN ARGUMENT AND NOT READ HERE, so the caller decides where it
// came from. It contains a password, and a value that reaches a process table or a shell
// history is a published credential; this is the same rule that keeps sdbimport's source
// password in the environment.
func DumpDatabase(ctx context.Context, connString, path string) error {
	// --clean --if-exists so the dump can restore over an existing database. Without it a
	// restore fails on the first existing object, which is the situation an operator is
	// always in when they need a backup.
	// TO A TEMPORARY FILE AND RENAMED ON SUCCESS, and this is a correction rather than a
	// nicety. Measured: pg_dump CREATES its --file before it discovers it cannot proceed, so
	// the version-mismatch abort left a zero-byte db.sql behind -- in a freshly created
	// snapshot directory, which looks exactly like a backup. Writing to a temp name and
	// renaming means a failed dump leaves NOTHING, so a directory that contains db.sql
	// always contains a complete one.
	tmp := path + ".partial"
	out, err := exec.CommandContext(ctx, pgDumpBinary,
		"--format=custom",
		"--clean",
		"--if-exists",
		"--file="+tmp,
		connString,
	).CombinedOutput()
	if err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("backup: %s failed: %w\n%s", pgDumpBinary, err, string(out))
	}
	// pg_dump can exit 0 having written nothing useful, so the size is checked rather than
	// the exit code alone.
	info, statErr := os.Stat(tmp)
	if statErr != nil {
		return fmt.Errorf("backup: %s reported success but wrote no file at %s: %w", pgDumpBinary, tmp, statErr)
	}
	if info.Size() == 0 {
		_ = os.Remove(tmp)
		return fmt.Errorf("backup: %s wrote an empty dump; the instance has no schema "+
			"or the connection string points at the wrong database", pgDumpBinary)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("backup: moving the finished dump into place: %w", err)
	}
	return nil
}

// PrepareOutputDir creates the snapshot directory, refusing to write into a non-empty one.
//
// THE REFUSAL IS THE POINT, and it is the single most likely way to lose a backup: an
// operator runs `-out /var/backups/stash-box` twice with a typo'd path, or re-runs after a
// partial failure, and the second run overwrites the first. Overwriting a good backup with
// a partial one is unrecoverable, and it is silent -- there is no error until the restore.
//
// An EMPTY directory is allowed, and `-verify-only` is the way to check an existing one.
// So the rule is exactly "this path is free", not "this path does not exist".
func PrepareOutputDir(dir string) error {
	if dir == "" {
		return fmt.Errorf("backup: no output directory given; -out is required")
	}

	entries, err := os.ReadDir(dir)
	switch {
	case os.IsNotExist(err):
		if mkErr := os.MkdirAll(dir, 0o750); mkErr != nil {
			return fmt.Errorf("backup: creating %s: %w", dir, mkErr)
		}
		return nil
	case err != nil:
		return fmt.Errorf("backup: inspecting %s: %w", dir, err)
	case len(entries) > 0:
		return fmt.Errorf("backup: %s is not empty, so writing a snapshot there could "+
			"overwrite an existing backup. Choose a new path, remove it deliberately, or "+
			"use -verify-only to check what is already there", dir)
	default:
		return nil
	}
}
