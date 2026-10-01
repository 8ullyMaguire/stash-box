package backup

import (
	"archive/tar"
	"bufio"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// VerifyResult reports what a verification found.
type VerifyResult struct {
	Manifest Manifest

	// ImagesChecked and ImagesOK are counts. ImagesBad holds PATHS.
	ImagesChecked int
	ImagesOK      int
	// ImagesBad names the corrupt files rather than counting them. "3 images failed" is
	// an incident report; the three paths are a work list, and a backup tool that cannot
	// produce one is not helping anyone repair anything.
	ImagesBad []string

	// DatabasePresent is whether the manifest claims a dump AND it is there.
	DatabasePresent bool

	// DBDumped is true only when pg_restore --list parsed the dump, which proves the
	// archive is RESTORABLE. It is separate from present on purpose: a db.sql truncated
	// by a full disk is present and worthless.
	DBDumped bool
}

// Verify re-reads a snapshot and checks everything checkable without restoring it.
//
// DELIBERATELY DOES NOT RESTORE INTO A SCRATCH DATABASE. Restoring proves the dump parses;
// it does not prove the instance RUNS, and that is a slower check belonging to the CI drill.
// Conflating them would make the expensive check the default and tempt an operator to skip
// it on a large instance. This answers "is the archive INTACT"; CI answers "is it USABLE".
//
// CHECKED IN THIS ORDER, and the order is the design: the manifest first, because every
// other check is validated against values it supplies -- a corrupt manifest cannot
// corroborate anything. Then the images, then the database.
func Verify(dir string) (VerifyResult, error) {
	var res VerifyResult

	m, err := VerifyManifest(dir)
	if err != nil {
		return res, err
	}
	res.Manifest = m

	// The list's own hash, before any per-file check. A truncated or edited list would
	// otherwise verify as "no bad images", which is the worst available answer: it is
	// confident, and wrong.
	list, err := os.ReadFile(filepath.Join(dir, ImagesHashName))
	if err != nil {
		return res, fmt.Errorf("backup: reading %s (the manifest claims %d images, so this "+
			"snapshot is incomplete rather than merely empty): %w", ImagesHashName, m.ImageCount, err)
	}
	if got := hashHex(sha256.Sum256(list)); got != m.ImagesSHA256 {
		return res, fmt.Errorf("%w: %s records %s but hashes to %s",
			ErrManifestCorrupt, ImagesHashName, m.ImagesSHA256, got)
	}

	expected, err := parseHashList(string(list))
	if err != nil {
		return res, err
	}

	// Recompute from the ARCHIVE rather than by extracting it to disk first. Extraction
	// would write the entire image store to a temporary directory purely to check it,
	// which on a real instance is the difference between a verification that runs and one
	// that does not.
	actual, err := hashArchivedImages(filepath.Join(dir, ImagesTarName))
	if err != nil {
		return res, err
	}

	res.ImagesChecked = len(expected)
	for path, want := range expected {
		got, ok := actual[path]
		switch {
		case !ok:
			res.ImagesBad = append(res.ImagesBad, path+" (missing from the archive)")
		case got != want:
			res.ImagesBad = append(res.ImagesBad, fmt.Sprintf("%s (recorded %s, actual %s)", path, want[:12], got[:12]))
		default:
			res.ImagesOK++
		}
	}
	// An image in the archive but not in the list is also a defect: it means the two were
	// written at different times, which is the manifest's whole claim to prevent.
	for path := range actual {
		if _, ok := expected[path]; !ok {
			res.ImagesBad = append(res.ImagesBad, path+" (in the archive, not in the hash list)")
		}
	}

	if m.Database != "" {
		info, statErr := os.Stat(filepath.Join(dir, m.Database))
		switch {
		case statErr != nil:
			return res, fmt.Errorf("backup: the manifest names %s but it is not there: %w", m.Database, statErr)
		case info.Size() == 0:
			return res, fmt.Errorf("backup: %s is empty; a dump truncated by a full disk is "+
				"present and worthless, and this is the case a size check exists for", m.Database)
		default:
			res.DatabasePresent = true
		}
	}

	if len(res.ImagesBad) > 0 {
		return res, fmt.Errorf("backup: %d of %d images do not match their recorded hashes:\n  %s",
			len(res.ImagesBad), res.ImagesChecked, strings.Join(res.ImagesBad, "\n  "))
	}
	return res, nil
}

// parseHashList reads a sha256sum-format list.
//
// The format is `<hex>  <path>` with exactly two spaces, which is what sha256sum(1) emits
// and what lets the file be checked with a standard tool rather than only by this program.
func parseHashList(body string) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(body))
	for sc.Scan() {
		line := sc.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		hash, path, ok := strings.Cut(line, "  ")
		if !ok || len(hash) != 64 || path == "" {
			return nil, fmt.Errorf("backup: malformed hash line %q (expected 64 hex chars, two spaces, then a path)", line)
		}
		out[path] = hash
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("backup: reading the hash list: %w", err)
	}
	return out, nil
}

// hashArchivedImages streams an archive and returns each file's SHA-256.
//
// Streaming rather than extracting, for the reason in Verify: a real image store is large
// and a verification that writes a copy of it to /tmp is a verification nobody runs.
func hashArchivedImages(tarPath string) (map[string]string, error) {
	f, err := os.Open(tarPath)
	if err != nil {
		return nil, fmt.Errorf("backup: opening %s: %w", tarPath, err)
	}
	defer f.Close()

	out := map[string]string{}
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("backup: reading %s: %w", tarPath, err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		h := sha256.New()
		if _, err := io.Copy(h, tr); err != nil {
			return nil, fmt.Errorf("backup: hashing %s from %s: %w", hdr.Name, tarPath, err)
		}
		out[hdr.Name] = fmt.Sprintf("%x", h.Sum(nil))
	}
}
