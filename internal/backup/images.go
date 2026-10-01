package backup

import (
	"archive/tar"
	"crypto/sha256"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ImageResult reports what was archived, for the manifest and for the operator.
type ImageResult struct {
	// Count is how many files were archived.
	Count int
	// SHA256 is the hash of the images.sha256 LIST, recorded in the manifest so the list
	// is covered as well as its contents. Without it a truncated list verifies as
	// "no bad images", which is the worst possible answer.
	SHA256 string
	// Bytes is the total archived, for the operator's summary line.
	Bytes int64
	// Skipped names what was NOT archived. Returned rather than logged-and-forgotten
	// because a snapshot that silently drops a file it cannot read is a snapshot that
	// silently loses data, and the caller is the only place that can report it.
	Skipped []string
}

// ArchiveImages tars src into dir/images.tar and writes dir/images.sha256.
//
// EVERY FILE IS HASHED INDIVIDUALLY, and that is what makes corruption diagnosable. A
// single hash over the whole tree says "something is wrong" and names nothing; a per-file
// list says which image. Images are stored by UUID filename rather than by content hash, so
// a hash cannot be derived from the name and must be computed.
//
// HASH WHILE COPYING, NEVER IN A SECOND PASS. Reading the store once and feeding the same
// bytes to both the tar writer and the hasher is not an optimisation -- a second pass reads
// a store that may have changed in between, and would then produce a hash of bytes that
// were never archived. A snapshot that verifies against hashes of different bytes is worse
// than one with no hashes.
//
// MODES AND MTIMES ARE PRESERVED. A restored image that lost its mode is a regression the
// restore does not report, and it is discovered when something cannot read it.
//
// PATHS ARE SORTED before writing, which makes two snapshots of an unchanged store produce
// byte-identical hash lists. Without that, diffing two hash lists tells you nothing, since
// the walk order of a directory is not stable.
func ArchiveImages(src, dir string) (ImageResult, error) {
	var res ImageResult

	if src == "" {
		return res, fmt.Errorf("backup: no image location configured; an image-less snapshot " +
			"must be taken with -no-db, and an image snapshot needs a real store")
	}
	info, err := os.Stat(src)
	if err != nil {
		return res, fmt.Errorf("backup: the image store %s is not readable: %w", src, err)
	}
	if !info.IsDir() {
		return res, fmt.Errorf("backup: the image store %s is not a directory", src)
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return res, fmt.Errorf("backup: creating %s: %w", dir, err)
	}

	// Collect, then sort, then write -- and the sort is kept even though WalkDir already
	// walks in lexical order (measured: a.jpg, c.jpg, m/a.jpg, m/b.jpg, z.jpg).
	//
	// It is kept DELIBERATELY as a guarantee rather than as a repair. WalkDir's ordering
	// is documented behaviour today, but "the output happens to be sorted because the
	// walker is" is a property of a caller, not of this function -- switch to a different
	// walk, or hand ArchiveImages a caller-built list, and the hash lists silently stop
	// being diffable. A test that asserts determinism PASSES either way, which is
	// precisely why the sort is here rather than trusted to the walker: the mutation that
	// removes it cannot be caught from here, so the guarantee has to be in the code.
	var rels []string
	err = filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(src, path)
		if relErr != nil {
			return relErr
		}
		if !d.Type().IsRegular() {
			res.Skipped = append(res.Skipped, rel)
			return nil
		}
		rels = append(rels, rel)
		return nil
	})
	if err != nil {
		return res, fmt.Errorf("backup: walking the image store: %w", err)
	}
	sort.Strings(rels)

	tarPath := filepath.Join(dir, ImagesTarName)
	tf, err := os.Create(tarPath)
	if err != nil {
		return res, fmt.Errorf("backup: creating %s: %w", tarPath, err)
	}
	defer tf.Close()

	tw := tar.NewWriter(tf)
	var lines []string

	for _, rel := range rels {
		full := filepath.Join(src, rel)
		n, sum, err := addToTar(tw, full, rel)
		if err != nil {
			return res, err
		}
		res.Count++
		res.Bytes += n
		lines = append(lines, fmt.Sprintf("%s  %s", sum, filepath.ToSlash(rel)))
	}

	if err := tw.Close(); err != nil {
		return res, fmt.Errorf("backup: finishing %s: %w", tarPath, err)
	}
	if err := tf.Sync(); err != nil {
		return res, fmt.Errorf("backup: syncing %s: %w", tarPath, err)
	}

	// A trailing newline even for zero images, so the file is a well-formed hash list
	// rather than an empty file that a checker has to special-case.
	list := strings.Join(lines, "\n")
	if list != "" {
		list += "\n"
	}
	listPath := filepath.Join(dir, ImagesHashName)
	if err := os.WriteFile(listPath, []byte(list), 0o640); err != nil {
		return res, fmt.Errorf("backup: writing %s: %w", listPath, err)
	}

	// Read the list BACK for its hash rather than hashing the string: the file on disk is
	// what a checker will read, so that is what has to be covered.
	written, err := os.ReadFile(listPath)
	if err != nil {
		return res, fmt.Errorf("backup: re-reading %s: %w", listPath, err)
	}
	res.SHA256 = hashHex(sha256.Sum256(written))

	return res, nil
}

// addToTar streams one file into the archive while hashing the same bytes.
//
// One read, one hash, and the hash necessarily describes the bytes that were archived --
// which is the property that makes the hash list worth having at all.
func addToTar(tw *tar.Writer, full, rel string) (int64, string, error) {
	f, err := os.Open(full)
	if err != nil {
		return 0, "", fmt.Errorf("backup: opening %s: %w", full, err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return 0, "", fmt.Errorf("backup: statting %s: %w", full, err)
	}

	hdr, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return 0, "", fmt.Errorf("backup: building a tar header for %s: %w", rel, err)
	}
	hdr.Name = filepath.ToSlash(rel)
	if err := tw.WriteHeader(hdr); err != nil {
		return 0, "", fmt.Errorf("backup: writing the header for %s: %w", rel, err)
	}

	var sum hash.Hash = sha256.New()
	n, err := io.Copy(io.MultiWriter(tw, sum), f)
	if err != nil {
		return 0, "", fmt.Errorf("backup: copying %s: %w", rel, err)
	}
	return n, fmt.Sprintf("%x", sum.Sum(nil)), nil
}
