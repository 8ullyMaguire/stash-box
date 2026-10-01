package backup

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tree builds a small store and returns its root, so the tests do not each reinvent one.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o640))
	}
	return root
}

func TestArchiveImagesCountsAndRecordsTheList(t *testing.T) {
	src := tree(t, map[string]string{
		"a.jpg":          "content-of-a",
		"b.jpg":          "content-of-b",
		"sub/c.jpg":      "content-of-c",
		"sub/deep/d.jpg": "content-of-d",
	})
	dir := t.TempDir()

	res, err := ArchiveImages(src, dir)
	require.NoError(t, err)
	assert.Equal(t, 4, res.Count, "every file, including nested ones")
	assert.NotEmpty(t, res.SHA256, "the LIST's own hash must be recorded, or a truncated list verifies as 'no bad images'")
	assert.Positive(t, res.Bytes)
	assert.Empty(t, res.Skipped)

	_, err = os.Stat(filepath.Join(dir, ImagesTarName))
	require.NoError(t, err, "images.tar must exist")

	list, err := os.ReadFile(filepath.Join(dir, ImagesHashName))
	require.NoError(t, err)
	assert.Len(t, strings.Split(strings.TrimRight(string(list), "\n"), "\n"), 4,
		"one hash line per file, which is what makes corruption nameable")
	assert.Contains(t, string(list), "sub/c.jpg", "paths are relative to the store root, not absolute")
}

// DETERMINISM, and it is a separate test because it is a separate property.
//
// Two archives of an unchanged store must produce a byte-identical hash list. Without
// sorting, a directory's walk order varies between runs and diffing two hash lists tells
// you nothing -- so a snapshot taken nightly produces a "changed" diff every single time,
// and the signal that corruption detection depends on is trained out of the operator.
func TestArchiveImagesIsDeterministic(t *testing.T) {
	src := tree(t, map[string]string{
		"z.jpg": "z", "a.jpg": "a", "m/b.jpg": "b", "m/a.jpg": "ba", "c.jpg": "c",
	})
	dirA, dirB := t.TempDir(), t.TempDir()

	first, err := ArchiveImages(src, dirA)
	require.NoError(t, err)
	second, err := ArchiveImages(src, dirB)
	require.NoError(t, err)

	assert.Equal(t, first.SHA256, second.SHA256,
		"two archives of an unchanged store must be byte-identical")

	// The hash list is also SORTED, asserted directly rather than inferred from the two
	// archives agreeing. Two runs of the same input would agree even if the sort were
	// absent -- WalkDir happens to walk lexically -- so comparing them proves determinism
	// but NOT ordering, and only ordering is what makes two lists diffable.
	list, err := os.ReadFile(filepath.Join(dirA, ImagesHashName))
	require.NoError(t, err)
	var paths []string
	for _, line := range strings.Split(strings.TrimRight(string(list), "\n"), "\n") {
		_, p, _ := strings.Cut(line, "  ")
		paths = append(paths, p)
	}
	assert.True(t, sort.StringsAreSorted(paths),
		"the hash list must be sorted so two lists can be diffed: %v", paths)
}

// The mode is part of what is backed up, and losing it is invisible until something cannot
// read a restored image.
func TestArchiveImagesPreservesModes(t *testing.T) {
	src := t.TempDir()
	p := filepath.Join(src, "private.jpg")
	require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))

	dir := t.TempDir()
	res, err := ArchiveImages(src, dir)
	require.NoError(t, err)
	require.Equal(t, 1, res.Count)

	// Round-trip through the tar and check the mode survived.
	//
	// Compared against the mode ON DISK, not against the 0o600 that was requested. That
	// distinction was the bug in the first version of this test: it asserted an int64
	// against an os.FileMode and failed on a code path that was working perfectly, which
	// is the worst way for a test to be wrong -- it teaches you to distrust a correct
	// implementation. Reading the real mode off the file makes the assertion about the
	// ARCHIVER's behaviour rather than about the umask at test time.
	onDisk, err := os.Stat(p)
	require.NoError(t, err)

	entries := readTar(t, filepath.Join(dir, ImagesTarName))
	require.Contains(t, entries, "private.jpg")
	assert.Equal(t, onDisk.Mode().Perm(), entries["private.jpg"].mode.Perm(),
		"modes are preserved; a restored image that lost its mode is a regression the restore does not report")
}

func TestArchiveImagesRefusesAMissingStore(t *testing.T) {
	_, err := ArchiveImages(filepath.Join(t.TempDir(), "nope"), t.TempDir())
	require.Error(t, err, "a snapshot that silently archived nothing is worse than none")
	assert.Contains(t, err.Error(), "not readable")
}

func TestArchiveImagesRefusesAFileAsTheStore(t *testing.T) {
	f := filepath.Join(t.TempDir(), "notadir")
	require.NoError(t, os.WriteFile(f, []byte("x"), 0o640))
	_, err := ArchiveImages(f, t.TempDir())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a directory")
}

// An EMPTY store must record zero, not fail and not lie. A snapshot of an instance with no
// images yet is a valid snapshot.
func TestArchiveImagesHandlesAnEmptyStore(t *testing.T) {
	dir := t.TempDir()
	res, err := ArchiveImages(t.TempDir(), dir)
	require.NoError(t, err)
	assert.Equal(t, 0, res.Count)
	assert.NotEmpty(t, res.SHA256, "even an empty list is a file, and its hash is recorded")

	list, err := os.ReadFile(filepath.Join(dir, ImagesHashName))
	require.NoError(t, err)
	assert.Empty(t, list, "zero images is an empty hash list, not a missing one")
}
