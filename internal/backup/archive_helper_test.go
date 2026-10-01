package backup

import (
	"archive/tar"
	"io"
	"os"
	"testing"

	"github.com/stretchr/testify/require"
)

// tarEntry is what the tests need from an archived file: that it is present, and its mode.
type tarEntry struct {
	mode os.FileMode
	size int64
	body string
}

// readTar opens an archive and returns every regular file in it.
//
// The tests use this to assert on what was actually WRITTEN rather than on what the
// archiver reported, which is the distinction that catches a header claiming one mode and
// carrying another.
func readTar(t *testing.T, path string) map[string]tarEntry {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()

	out := map[string]tarEntry{}
	tr := tar.NewReader(f)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return out
		}
		require.NoError(t, err)
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		body, err := io.ReadAll(tr)
		require.NoError(t, err)
		out[hdr.Name] = tarEntry{mode: hdr.FileInfo().Mode(), size: hdr.Size, body: string(body)}
	}
}
