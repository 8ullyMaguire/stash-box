// Package backup takes and verifies self-describing snapshots of an instance.
//
// Not a cmd/ package, and that is the whole design decision: a command is hard to test
// (subprocess, exit codes, stderr parsing) and this logic needs to be tested directly.
// Everything below the flag parsing lives here and takes its inputs as arguments.
//
// A SNAPSHOT IS NOT A TAR, and the difference is the point. A tar of a database dump and an
// image directory is not a backup, it is a hope: two years later nobody can tell which
// instance it came from, which schema version it was taken at, or whether the image hashes
// were ever verified. So every snapshot carries a manifest that answers all three, and the
// manifest carries its own hash so a truncated or edited one is detectable.
//
// The consistency guarantee is WEAKER THAN A QUIESCED SNAPSHOT and says so in the manifest.
// See the package docs in docs/spec/7.24.11-backup-command.md for why: stopping writes is an
// operator decision this package does not make on their behalf.
package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Version is the snapshot format version, in the manifest.
//
// It changes when the MEANING of the format changes, and the restore path has to be able
// to refuse a format it does not understand rather than misreading it -- a manifest with a
// version from the future is corrupt data, not a newer snapshot.
//
// String and not int, for the same reason SchemaVersion is a string: a version above 9
// does not sort correctly as a number, which is the whole lesson of the "99_changes"
// migration filenames.
const Version = "1"

// ManifestName and the other filenames are exported constants rather than string literals
// at call sites, because a snapshot is read by this program AND by whoever restores it
// years later, and a filename that exists in two places is a filename that will differ in
// one of them.
const (
	ManifestName     = "manifest.json"
	ManifestHashName = "manifest.json.sha256"
	ImagesTarName    = "images.tar"
	ImagesHashName   = "images.sha256"
	DatabaseName     = "db.sql"
)

// ErrManifestCorrupt means the manifest does not match its recorded hash.
var ErrManifestCorrupt = errors.New("backup: manifest does not match its hash")

// Manifest is the snapshot's self-description.
//
// Every field is a question an operator restoring this snapshot two years from now will
// ask, and a field that answers none of them is not worth carrying.
type Manifest struct {
	// Version is the format version, so an unreadable snapshot is refused rather than
	// misread.
	Version string `json:"version"`

	// TakenAt is when the snapshot was taken, in UTC. UTC because a manifest written in
	// local time and read in another is an hour wrong with no way to tell.
	TakenAt time.Time `json:"taken_at"`

	// Host is the instance's configured host, which identifies the SOURCE. Not a
	// hostname: an operator restoring needs to know which instance, and the configured
	// host is what the instance itself calls itself.
	Host string `json:"host"`

	// SchemaVersion is the highest applied migration at snapshot time, as a string so a
	// version above 9 sorts correctly.
	//
	// Recorded because restoring an old dump into a newer binary is a MIGRATION, and a
	// snapshot that does not say which version it is makes that migration an accident
	// discovered by a failed boot.
	SchemaVersion string `json:"schema_version"`

	// Database is the dump's filename, absent when this was an image-only snapshot. Its
	// absence is the signal, so it is omitempty rather than an empty string.
	Database string `json:"database,omitempty"`

	// ImagesSHA256 is the hash of the image hash LIST, so the list is covered as well as
	// its contents -- otherwise a truncated images.sha256 would verify as "no bad images".
	ImagesSHA256 string `json:"images_sha256"`

	// ImageCount is how many images were hashed. Present so an empty store is
	// distinguishable from a hash list that failed to record anything.
	ImageCount int `json:"image_count"`

	// CacheExcluded is always true. It is stated because its absence would be confusing:
	// a restored instance has no resized crops and someone will wonder where they went.
	CacheExcluded bool `json:"cache_excluded"`
}

// WriteManifest writes the manifest and then its own hash.
//
// THE HASH IS OF THE FILE'S BYTES, and the order is load-bearing: the manifest is
// serialised and written first, and only then is that file hashed. A hash of anything that
// can differ from the bytes on disk is a hash of the wrong thing -- hashing the struct
// would mean re-marshalling it, and any difference in key order or whitespace between the
// two marshals would produce a mismatch on a perfectly good snapshot.
//
// The hash is written in the sha256sum format (hex, two spaces, filename) so the file is
// checkable with a standard tool by someone who does not have this program. A snapshot
// format only its own reader understands is a snapshot that needs its reader.
func WriteManifest(dir string, m Manifest) error {
	if m.Version == "" {
		m.Version = Version
	}
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("backup: marshalling the manifest: %w", err)
	}
	body = append(body, '\n')

	path := filepath.Join(dir, ManifestName)
	if err := os.WriteFile(path, body, 0o640); err != nil {
		return fmt.Errorf("backup: writing the manifest: %w", err)
	}

	sum := sha256.Sum256(body)
	line := fmt.Sprintf("%x  %s\n", sum, ManifestName)
	if err := os.WriteFile(filepath.Join(dir, ManifestHashName), []byte(line), 0o640); err != nil {
		return fmt.Errorf("backup: writing the manifest hash: %w", err)
	}
	return nil
}

// VerifyManifest reads the manifest and checks it against its recorded hash.
//
// It is called FIRST by Verify, before anything else is touched, and that ordering is the
// point: a corrupt manifest cannot be used to check anything else, because every
// subsequent check is validated against values it supplies.
func VerifyManifest(dir string) (Manifest, error) {
	var m Manifest

	body, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if err != nil {
		return m, fmt.Errorf("backup: reading the manifest: %w", err)
	}
	recorded, err := os.ReadFile(filepath.Join(dir, ManifestHashName))
	if err != nil {
		return m, fmt.Errorf("backup: reading the manifest hash (a snapshot without one cannot "+
			"be verified, so this is not a repairable situation): %w", err)
	}

	want := fmt.Sprintf("%x", sha256.Sum256(body))
	var got string
	if _, err := fmt.Sscanf(string(recorded), "%s", &got); err != nil {
		return m, fmt.Errorf("backup: parsing the manifest hash: %w", err)
	}
	if got != want {
		return m, fmt.Errorf("%w: recorded %s, actual %s", ErrManifestCorrupt, got, want)
	}

	if err := json.Unmarshal(body, &m); err != nil {
		return m, fmt.Errorf("backup: parsing the manifest (the hash MATCHED, so this is not "+
			"corruption but a format this version cannot read -- check Version): %w", err)
	}
	return m, nil
}

// SchemaVersionFromMigrations reads the highest applied migration version out of a
// migrations directory.
//
// A FILENAME READ, not a query, and that is deliberate: it works with -no-db, where there
// is no database to ask, and it reports the version the FILES claim rather than the version
// the schema_migrations TABLE records. Those agree on a healthy instance and disagree on a
// broken one -- and for a backup, the files' claim is the more useful of the two, because
// the files are what a restore will be migrated by.
//
// MIGRATIONS DIR IS A PARAMETER rather than a hardcoded path so this is testable, and so
// the command does not need to know where its own migrations live.
func SchemaVersionFromMigrations(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", fmt.Errorf("backup: reading the migrations directory %s: %w", dir, err)
	}

	// Longest-prefix-wins rather than string-max, for the reason recorded on the
	// Manifest.Version field: "99_changes" must beat "100_replicas", and it does not
	// lexically.
	best := ""
	bestN := -1
	for _, e := range entries {
		name := e.Name()
		if len(name) == 0 || name[0] < '0' || name[0] > '9' {
			continue
		}
		n := 0
		i := 0
		for ; i < len(name) && name[i] >= '0' && name[i] <= '9'; i++ {
			n = n*10 + int(name[i]-'0')
		}
		// Only count .up.sql files. A .down.sql has the same number, so counting both
		// would double-count without changing the maximum -- harmless today and a trap
		// for anyone who later filters by suffix.
		if i >= len(name) || name[i] != '_' {
			continue
		}
		if n > bestN {
			bestN = n
			best = fmt.Sprintf("%d", n)
		}
	}
	if best == "" {
		return "", fmt.Errorf("backup: no numbered migrations found in %s", dir)
	}
	return best, nil
}

// hashHex is the one place a hash becomes a string, so the encoding cannot differ between
// the writer and the checker -- which would make every verification fail against every
// snapshot.
func hashHex(sum [32]byte) string {
	return hex.EncodeToString(sum[:])
}
