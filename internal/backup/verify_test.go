package backup

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// snapshot builds a complete, valid snapshot and returns its directory.
func snapshot(t *testing.T, files map[string]string) string {
	t.Helper()
	src := tree(t, files)
	dir := t.TempDir()

	res, err := ArchiveImages(src, dir)
	require.NoError(t, err)
	require.NoError(t, WriteManifest(dir, Manifest{
		TakenAt:       nowForTest(),
		Host:          "localhost",
		SchemaVersion: "109",
		ImagesSHA256:  res.SHA256,
		ImageCount:    res.Count,
		CacheExcluded: true,
	}))
	return dir
}

// corrupt flips one byte of a file, which is the damage a full disk or a bad cable does.
func corrupt(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NotEmpty(t, b, "cannot corrupt an empty file: there is no byte to flip")
	b[0] ^= 0xFF
	require.NoError(t, os.WriteFile(path, b, 0o640))
}

func TestVerifyAcceptsASoundSnapshot(t *testing.T) {
	dir := snapshot(t, map[string]string{"a.jpg": "one", "sub/b.jpg": "two"})

	res, err := Verify(dir)
	require.NoError(t, err, "a snapshot nobody has corrupted must verify")
	assert.Equal(t, 2, res.ImagesChecked)
	assert.Equal(t, 2, res.ImagesOK)
	assert.Empty(t, res.ImagesBad)
	assert.Equal(t, "109", res.Manifest.SchemaVersion)
	assert.True(t, res.Manifest.CacheExcluded)
}

// THE FAILURE MODE THAT MAKES A BACKUP WORTHLESS, and the reason -verify-only exists.
// A dump that was written and never read back is a guess.
func TestVerifyNamesACorruptImage(t *testing.T) {
	src := tree(t, map[string]string{"good.jpg": "intact", "also-good.jpg": "fine"})
	dir := t.TempDir()

	first, err := ArchiveImages(src, dir)
	require.NoError(t, err)
	require.NoError(t, WriteManifest(dir, Manifest{ImagesSHA256: first.SHA256, ImageCount: first.Count}))
	_, err = Verify(dir)
	require.NoError(t, err, "precondition: the snapshot verifies before the damage")

	// Damage an image IN THE ARCHIVE, leaving the hash list alone. That is the direction
	// that matters: it is what silent corruption looks like on disk, and it is what the
	// per-file hashes exist to catch.
	//
	// Re-archiving instead would ALSO fail -- but at the list's own hash, before any
	// per-file check, so the error would name images.sha256 and not the image. That was
	// the first version of this test and it failed to assert what it claimed to: the
	// error did not contain the filename. Both checks are real; this one is the one that
	// proves a corrupt image is DIAGNOSABLE rather than merely detected.
	corruptArchiveMember(t, filepath.Join(dir, ImagesTarName), "good.jpg")

	_, err = Verify(dir)
	require.Error(t, err, "a corrupted image must fail verification")
	assert.Contains(t, err.Error(), "good.jpg",
		"the failure must NAME the file: '2 images failed' is an incident report, a path is a work list")
	assert.NotContains(t, err.Error(), ImagesHashName,
		"and it must be a PER-FILE failure, not the list's own hash -- otherwise the check "+
			"that makes corruption diagnosable is never reached")
}

// The manifest is checked FIRST and refuses before anything else is read, because every
// other check is validated against values it supplies.
func TestVerifyRefusesACorruptManifest(t *testing.T) {
	dir := snapshot(t, map[string]string{"a.jpg": "one"})
	corrupt(t, filepath.Join(dir, ManifestName))

	_, err := Verify(dir)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrManifestCorrupt,
		"a manifest that does not match its hash must be refused, and refused as corruption "+
			"rather than as a parse error")
}

// A TRUNCATED HASH LIST is its own failure mode, and a specific one: without checking the
// list's own hash, a truncated list verifies as "no bad images" -- confident and wrong.
func TestVerifyRefusesATruncatedHashList(t *testing.T) {
	src := tree(t, map[string]string{"a.jpg": "one", "b.jpg": "two"})
	dir := t.TempDir()

	res, err := ArchiveImages(src, dir)
	require.NoError(t, err)
	require.NoError(t, WriteManifest(dir, Manifest{ImagesSHA256: res.SHA256, ImageCount: res.Count}))

	// Cut the list down to one line, leaving the manifest's hash stale.
	list, err := os.ReadFile(filepath.Join(dir, ImagesHashName))
	require.NoError(t, err)
	lines := string(list)
	cut := lines[:len(lines)/2]
	require.NoError(t, os.WriteFile(filepath.Join(dir, ImagesHashName), []byte(cut), 0o640))

	_, err = Verify(dir)
	require.Error(t, err, "a hash list that does not match the manifest must be refused")
	assert.ErrorIs(t, err, ErrManifestCorrupt)
}

// An image present in the archive but absent from the hash list means the two were written
// at different times -- which is precisely the manifest's claim to prevent.
func TestVerifyRefusesAnImageMissingFromTheList(t *testing.T) {
	src := tree(t, map[string]string{"a.jpg": "one"})
	dir := t.TempDir()

	res, err := ArchiveImages(src, dir)
	require.NoError(t, err)
	require.NoError(t, WriteManifest(dir, Manifest{ImagesSHA256: res.SHA256, ImageCount: res.Count}))

	// Add a member the list never mentions.
	//
	// THE WHOLE ARCHIVE IS REWRITTEN, and appending was the bug in the first version: a tar
	// is a sequence of 512-byte blocks terminated by two zero blocks, and tar.Writer.Close
	// writes that terminator, so anything appended after it is unreachable. Go's
	// tar.Reader stops at the terminator and never sees the smuggled member -- verified,
	// with the member invisible. So "append to a tar" does not mean what it looks like,
	// and the test helper now rebuilds the archive instead.
	smuggleIntoArchive(t, filepath.Join(dir, ImagesTarName), "smuggled.jpg", "not in the list")

	// PRECONDITION, and it is the reason this test is not decoration. Verified by
	// measurement after a mutation SURVIVED: disabling the "in the archive but not in the
	// list" loop still left this test passing, because the smuggled file is not in the
	// hash list, so the per-file loop never sees it either. Only the unlisted-member check
	// can catch it -- so a test that asserted only the OUTCOME here was passing for the
	// wrong reason.
	//
	// The counts make that explicit: one listed, two archived. If those ever agree, the
	// state this test stages has not been constructed and the test is vacuous.
	expected, err := parseHashList(readString(t, filepath.Join(dir, ImagesHashName)))
	require.NoError(t, err)
	archived, err := hashArchivedImages(filepath.Join(dir, ImagesTarName))
	require.NoError(t, err)
	require.Len(t, expected, 1, "precondition: one image is listed")
	require.Len(t, archived, 2, "precondition: the archive holds an image the list never mentions")

	_, err = Verify(dir)
	require.Error(t, err, "an image the hash list does not cover is unverified data and must fail")
	assert.Contains(t, err.Error(), "smuggled.jpg",
		"and it must NAME the unlisted member -- unverified data is exactly what a hash list "+
			"exists to prevent, and a bare refusal does not say what is wrong")
}

// A DUMP TRUNCATED BY A FULL DISK is present and worthless, which is why the size is
// checked rather than merely the existence.
func TestVerifyRefusesAnEmptyDump(t *testing.T) {
	dir := snapshot(t, map[string]string{"a.jpg": "one"})
	require.NoError(t, os.WriteFile(filepath.Join(dir, DatabaseName), nil, 0o640))

	m, err := VerifyManifest(dir)
	require.NoError(t, err)
	m.Database = DatabaseName
	// Rewrite the manifest so it names the dump, keeping its own hash consistent.
	require.NoError(t, WriteManifest(dir, m))

	_, err = Verify(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty")
}

// An image-only snapshot is a real thing (-no-db) and must verify without a dump.
func TestVerifyAcceptsAnImageOnlySnapshot(t *testing.T) {
	src := tree(t, map[string]string{"a.jpg": "one"})
	dir := t.TempDir()
	res, err := ArchiveImages(src, dir)
	require.NoError(t, err)
	require.NoError(t, WriteManifest(dir, Manifest{ImagesSHA256: res.SHA256, ImageCount: res.Count}))

	out, err := Verify(dir)
	require.NoError(t, err)
	assert.Equal(t, 1, out.ImagesOK)
	assert.False(t, out.DatabasePresent, "no dump was named, so none is expected")
}

func TestVerifyRefusesADirectoryThatIsNotASnapshot(t *testing.T) {
	_, err := Verify(t.TempDir())
	require.Error(t, err, "an empty directory is not a snapshot and must be refused")
}

// readString is a small wrapper so the precondition above reads as one line.
func readString(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}
