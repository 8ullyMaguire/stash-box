// Command backup takes and verifies a self-describing snapshot of a stash-box instance.
//
// Usage:
//
//	backup -out DIR [-config PATH] [-verify-only] [-no-db] [-quiet]
//	backup -verify-only DIR
//	backup -verify-only -out DIR
//
// WHAT A SNAPSHOT IS, and why it is not a tar. A tar of a database dump and an image
// directory is not a backup, it is a hope: two years later nobody can tell which instance
// it came from, which schema version it was taken at, or whether the image hashes were ever
// verified. Every snapshot therefore carries a manifest answering all three, and the
// manifest carries its own hash. See docs/spec/7.24.11-backup-command.md.
//
// THE CONSISTENCY GUARANTEE IS WEAKER THAN A QUIESCED SNAPSHOT, deliberately and visibly.
// The dump is taken first and the image store second, with the image hashes computed after
// the copy, so an image written mid-snapshot lands on one side of that boundary or the
// other. A true quiesced snapshot means stopping writes, and that is an operator decision
// this command does not make on their behalf.
//
// THE DATABASE CONNECTION STRING IS NEVER A FLAG. It contains a password, and a flag lands
// in the shell history and in `ps` output. It is read from the config file or the
// environment, exactly as sdbimport reads its source credential from SDBSRC_USER and
// SDBSRC_PASS.
//
// VERIFY IS NOT RESTORE. -verify-only checks that the archive is INTACT; the restore drill
// (scripts/backup-drill.sh) checks that it is USABLE. They are separate because conflating
// them would make the expensive check the default.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/viper"

	"github.com/stashapp/stash-box/internal/backup"
	"github.com/stashapp/stash-box/internal/config"
)

// timeLayout is the timestamp format used in both the manifest display and the summary.
//
// RFC 3339 with an explicit offset, so a snapshot verified in another timezone prints the
// time it was actually taken rather than a local rendering of it.
const timeLayout = "2006-01-02T15:04:05Z07:00"

// options are the parsed flags, as a struct so run() takes one argument and is testable.
type options struct {
	out        string
	configPath string
	verifyOnly bool
	noDB       bool
	quiet      bool
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		// NO PREFIX ADDED HERE, which is a correction rather than a style choice.
		//
		// Every error from internal/backup already begins "backup: " -- a library error
		// should name its own package, because it is also returned to callers that are not
		// this main. Adding the prefix again printed "backup: backup: pg_dump is version
		// 16.15 but the server is 18.6", and doubled prefixes are exactly the sort of
		// noise that trains an operator to skim past an error line.
		//
		// The errors that do NOT carry the prefix are the ones written here, and each says
		// "backup:" itself.
		fmt.Fprintf(os.Stderr, "%v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	var opt options
	fs := flag.NewFlagSet("backup", flag.ContinueOnError)
	fs.StringVar(&opt.out, "out", "", "directory to write the snapshot into (required unless -verify-only)")
	fs.StringVar(&opt.configPath, "config", "", "path to the stash-box config file")
	fs.BoolVar(&opt.verifyOnly, "verify-only", false, "verify an existing snapshot and exit")
	fs.BoolVar(&opt.noDB, "no-db", false, "snapshot images only, skipping the database dump")
	fs.BoolVar(&opt.quiet, "quiet", false, "suppress per-file progress (progress goes to stderr either way)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// Progress goes to STDERR so -out and any piped output are never polluted by it. This
	// is the house pattern from sdbimport and it is not cosmetic: a progress line written
	// to stdout would end up in a redirect that an operator pointed at the manifest.
	progress := func(format string, args ...any) {
		if !opt.quiet {
			fmt.Fprintf(os.Stderr, format+"\n", args...)
		}
	}

	// POSITIONAL ARG, so `backup -verify-only DIR` works alongside `-out DIR`.
	//
	// Taken from fs.Args() rather than os.Args, and that is a bug fix rather than a style
	// choice: reading the global would ignore whatever run() was actually given, so the
	// command's behaviour would depend on how the process was invoked rather than on its
	// arguments. Nothing catches that in a shell -- it works -- and it breaks the moment
	// run() is called from a test with a different slice.
	if rest := fs.Args(); len(rest) > 0 {
		if opt.out != "" {
			return fmt.Errorf("backup: snapshot directory given twice: -out %s and %s", opt.out, rest[0])
		}
		opt.out = rest[0]
	}

	if opt.verifyOnly {
		return runVerify(opt, progress)
	}
	return runSnapshot(opt, progress)
}

func runVerify(opt options, progress func(string, ...any)) error {
	dir := opt.out
	if dir == "" {
		return errors.New("backup: -verify-only needs a snapshot directory: pass -out DIR or `backup -verify-only DIR`")
	}

	res, err := backup.Verify(dir)
	if err != nil {
		return err
	}

	m := res.Manifest
	progress("verified %s", dir)
	progress("  taken      %s", m.TakenAt.Format(timeLayout))
	progress("  schema     %s", m.SchemaVersion)
	progress("  images     %d ok, %d bad", res.ImagesOK, len(res.ImagesBad))
	if res.DatabasePresent {
		progress("  database   %s", m.Database)
	} else {
		progress("  database   none (image-only snapshot)")
	}
	progress("  cache      excluded (regenerated from originals)")

	// The summary line goes to stdout because it is the RESULT, not progress, and an
	// operator checking a snapshot in a script wants to consume it.
	fmt.Printf("%s: %d images ok, schema %s, taken %s\n",
		dir, res.ImagesOK, m.SchemaVersion, m.TakenAt.Format(timeLayout))
	return nil
}

func runSnapshot(opt options, progress func(string, ...any)) error {
	if opt.out == "" {
		return errors.New("backup: -out is required: name the directory the snapshot should be written into")
	}

	// The tools are checked BEFORE anything is written, so a missing pg_dump cannot leave
	// a plausible-looking partial snapshot behind.
	if !opt.noDB {
		if err := backup.RequirePostgresTools(); err != nil {
			return err
		}
	}

	// CONFIG WIRING, AND THE ORDER IS LOAD-BEARING. ReadInConfig() must come FIRST:
	// config.InitializeDefaults() ends in viper.WriteConfig(), so initialising before the
	// file has been read makes viper write its DEFAULTS over the real config -- silently
	// replacing the DSN, the JWT key and the session key. That is not a crash and not a
	// warning: the process starts happily against the wrong database and the operator's
	// config file is destroyed on disk. It happened to a live deployment during the
	// development of sdbimport, which is why the warning lives in that file and is
	// repeated here rather than left as tribal knowledge.
	//
	// A backup command is the LAST place this mistake should happen: it runs against a
	// production instance, usually unattended, and it is the one command whose failure to
	// read the config correctly would rewrite that config.
	if opt.configPath != "" {
		viper.SetConfigFile(opt.configPath)
		if err := viper.ReadInConfig(); err != nil {
			return fmt.Errorf("backup: reading config %s: %w", opt.configPath, err)
		}
	}
	if err := config.Initialize(); err != nil {
		return fmt.Errorf("backup: loading the config: %w", err)
	}

	// AN S3 IMAGE BACKEND MEANS THERE IS NO LOCAL STORE TO COPY, and a snapshot that
	// restores to an instance with no images is worse than no snapshot: it looks complete.
	// Refuse rather than quietly produce an image-less archive.
	if config.GetImageBackend() == config.S3Backend {
		return errors.New("backup: this instance stores images in S3, so there is no local image " +
			"store to archive and a snapshot would restore to an instance with no images. " +
			"Back the S3 bucket up separately with its own tooling")
	}

	m := backup.Manifest{
		// UTC, and set BEFORE anything can fail. A manifest with a zero TakenAt is worse
		// than one with a slightly wrong time: it looks like a placeholder rather than a
		// claim, so nobody can order two snapshots by age, which is the first thing an
		// operator does when choosing which one to restore.
		TakenAt: time.Now().UTC(),
		Host:    config.GetHost(),
		// Always true. A restored instance has no resized crops and someone will wonder
		// where they went, so the snapshot says so rather than leaving it to be inferred.
		CacheExcluded: true,
	}

	// THE SCHEMA VERSION IS A FILENAME READ, not a query, and that is deliberate: it works
	// with -no-db where there is no database to ask, and it reports the version the
	// MIGRATION FILES claim rather than the version the schema_migrations table records.
	// Those agree on a healthy instance and disagree on a broken one -- and for a backup
	// the files are the more useful claim, because the files are what a restore migrates by.
	if v, err := appliedSchemaVersion(); err == nil {
		m.SchemaVersion = v
	} else {
		// Not fatal. An unreadable migrations directory should not stop someone taking an
		// image-only snapshot of a healthy store.
		progress("warning: could not determine the schema version: %v", err)
	}

	if !opt.noDB {
		conn := config.GetDatabasePath()
		if conn == "" {
			return errors.New("backup: no database is configured; run stash-box once, or pass -no-db for an image-only snapshot")
		}
		// The version check happens HERE, with the connection string in hand and BEFORE
		// the output directory is prepared. Placed earlier it would need the config read
		// first, which means the config-ordering hazard below would move above it; placed
		// later, pg_dump would already have created db.sql before discovering it cannot
		// proceed. This position refuses while still writing nothing.
		if err := backup.RequireDumpToolMatchesServer(context.Background(), conn); err != nil {
			// Returned as-is: the backup package already prefixes its errors with
			// "backup: ", and main() adds that prefix again. Wrapping it here produced
			// "backup: backup: ..." -- harmless in substance and exactly the sort of
			// noise that trains an operator to skip an error line.
			return err
		}

		path := filepath.Join(opt.out, backup.DatabaseName)
		progress("dumping the database to %s", path)
		if err := backup.DumpDatabase(context.Background(), conn, path); err != nil {
			return err
		}
		m.Database = backup.DatabaseName
	}

	location := config.GetImageLocation()
	if location == "" {
		if opt.noDB {
			return errors.New("backup: no image location is configured, so there is nothing to archive")
		}
		return errors.New("backup: no image location is configured; set image_location or re-run with -no-db")
	}

	// THE OUTPUT DIRECTORY IS PREPARED LAST, after every check that can refuse. Creating it
	// first is what left a zero-byte db.sql inside an empty-looking snapshot directory when
	// the version check did not exist: the directory existed, so the failure looked like an
	// interrupted backup rather than a refused one. Now every refusal happens while the
	// path is still untouched, and a directory that exists afterwards holds a real snapshot.
	if err := backup.PrepareOutputDir(opt.out); err != nil {
		return err
	}

	progress("archiving %s", location)
	res, err := backup.ArchiveImages(location, opt.out)
	if err != nil {
		return err
	}
	m.ImagesSHA256 = res.SHA256
	m.ImageCount = res.Count

	if err := backup.WriteManifest(opt.out, m); err != nil {
		return err
	}

	progress("wrote %s", filepath.Join(opt.out, backup.ManifestName))
	for _, skipped := range res.Skipped {
		// Reported, not logged and forgotten: a snapshot that silently drops a file it
		// cannot read is a snapshot that silently loses data.
		progress("warning: skipped %s (not a regular file)", skipped)
	}

	fmt.Printf("%s: %d images (%.1f MiB), schema %s, database %v\n",
		opt.out, res.Count, float64(res.Bytes)/(1024*1024), m.SchemaVersion, m.Database != "")
	return nil
}

// appliedSchemaVersion reads the highest migration version from the embedded migration set.
func appliedSchemaVersion() (string, error) {
	return backup.SchemaVersionFromMigrations(migrationsDir)
}

// migrationsDir is the on-disk location of the migration files.
//
// A PATH RATHER THAN THE EMBEDDED FS, and the reason is that the backup command needs to
// record the version the BINARY will migrate a restored dump to -- which is a property of
// the installed files, and reading them from disk is what an operator can also inspect.
var migrationsDir = defaultMigrationsDir()

func defaultMigrationsDir() string {
	// Relative to the working directory first (a source checkout), then the two locations
	// a packaged install uses. An empty result is handled by the caller as "unknown", so
	// guessing is better than refusing to take a backup.
	for _, candidate := range []string{
		"internal/database/migrations/postgres",
		"/usr/share/stash-box/migrations/postgres",
		"/opt/stash-box/migrations/postgres",
	} {
		if info, err := os.Stat(candidate); err == nil && info.IsDir() {
			return candidate
		}
	}
	return "internal/database/migrations/postgres"
}
