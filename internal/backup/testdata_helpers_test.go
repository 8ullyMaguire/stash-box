package backup

import (
	"archive/tar"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// nowForTest is a FIXED timestamp, and that is the point.
//
// A manifest stamped with time.Now() would make two snapshots of an unchanged instance
// differ in their manifests, which is the same false signal the sorted hash list avoids for
// images. Pinning the clock makes a fixture reproducible, so a failing test means something
// changed rather than that a second elapsed.
func nowForTest() time.Time {
	return time.Date(2026, 10, 2, 0, 0, 0, 0, time.UTC)
}

// smuggleIntoArchive REWRITES an archive with one extra member.
//
// NOT AN APPEND, and that is the whole point of the rewrite. A tar is a sequence of 512-byte
// blocks terminated by two zero blocks; tar.Writer.Close writes that terminator, so a member
// appended afterwards is past the end of what tar.Reader will read. Go's reader stops at the
// terminator and never sees it -- measured, the member was invisible. The defect has to be
// staged by rebuilding the archive, because Verify's job is to catch a manifest and an
// archive that disagree and no correct archiver will produce that state on its own.
func smuggleIntoArchive(t *testing.T, tarPath, name, body string) {
	t.Helper()

	in, err := os.Open(tarPath)
	require.NoError(t, err)
	defer in.Close()

	var members []struct {
		hdr  tar.Header
		body string
	}
	tr := tar.NewReader(in)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		content, err := io.ReadAll(tr)
		require.NoError(t, err)
		members = append(members, struct {
			hdr  tar.Header
			body string
		}{*hdr, string(content)})
	}

	tmp := tarPath + ".rebuilt"
	out, err := os.Create(tmp)
	require.NoError(t, err)
	tw := tar.NewWriter(out)
	for _, m := range members {
		h := m.hdr
		h.Size = int64(len(m.body))
		require.NoError(t, tw.WriteHeader(&h))
		_, err = tw.Write([]byte(m.body))
		require.NoError(t, err)
	}
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: name, Mode: 0o640, Size: int64(len(body))}))
	_, err = tw.Write([]byte(body))
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, out.Close())
	require.NoError(t, in.Close())
	require.NoError(t, os.Rename(tmp, tarPath))
}

// corruptArchiveMember rewrites one member's bytes inside an existing archive, leaving the
// header alone.
//
// Corrupt the CONTENT and not the file on disk, because that is what silent corruption
// looks like: the archive is intact as a structure and wrong as data. Damaging the source
// file and re-archiving is a different test -- it also updates the hash list, so Verify
// refuses on the list's own hash and never reaches the per-file comparison.
func corruptArchiveMember(t *testing.T, tarPath, name string) {
	t.Helper()

	in, err := os.Open(tarPath)
	require.NoError(t, err)

	type member struct {
		hdr  tar.Header
		body string
	}
	var members []member
	tr := tar.NewReader(in)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		require.NoError(t, err)
		content, err := io.ReadAll(tr)
		require.NoError(t, err)
		members = append(members, member{*hdr, string(content)})
	}
	require.NoError(t, in.Close())

	tmp := filepath.Clean(tarPath) + ".rebuilt"
	out, err := os.Create(tmp)
	require.NoError(t, err)
	tw := tar.NewWriter(out)
	for _, m := range members {
		body := m.body
		if m.hdr.Name == name {
			require.NotEmpty(t, body, "cannot corrupt an empty member")
			b := []byte(body)
			b[0] ^= 0xFF
			body = string(b)
		}
		h := m.hdr
		h.Size = int64(len(body))
		require.NoError(t, tw.WriteHeader(&h))
		_, err = tw.Write([]byte(body))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, out.Close())
	require.NoError(t, os.Rename(tmp, tarPath))
}
