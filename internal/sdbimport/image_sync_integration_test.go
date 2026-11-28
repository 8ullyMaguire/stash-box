//go:build integration

package sdbimport

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"testing"

	"github.com/stashapp/stash-box/internal/config"
	dbtest "github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/queries"
)

type countedFetcher struct {
	calls  map[string]int
	bodies map[string][]byte
}

func (f *countedFetcher) Fetch(_ context.Context, url string) ([]byte, error) {
	f.calls[url]++
	body, ok := f.bodies[url]
	if !ok {
		return nil, ErrImageRefused
	}
	return body, nil
}

func jpegForTest(t *testing.T, w, h int, shade uint8) []byte {
	t.Helper()
	img := image.NewGray(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.Gray{Y: shade})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encoding test jpeg: %v", err)
	}
	return buf.Bytes()
}

func enableImagePlaneForTest(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	oldFetch, oldImages := config.C.ContentFetchSources, config.C.ImagesEnabled
	oldMedia, oldLocation, oldBackend := config.C.MediaDir, config.C.ImageLocation, config.C.ImageBackend
	config.C.ContentFetchSources = true
	config.C.ImagesEnabled = true
	config.C.MediaDir = dir
	config.C.ImageLocation = dir
	config.C.ImageBackend = string(config.FileBackend)
	t.Cleanup(func() {
		config.C.ContentFetchSources = oldFetch
		config.C.ImagesEnabled = oldImages
		config.C.MediaDir = oldMedia
		config.C.ImageLocation = oldLocation
		config.C.ImageBackend = oldBackend
	})
}

// The regression this guards is concrete: the old syncImagesFor stored ONE picture and skipped an entity that
// already had one. A gallery of two must store two, and a second identical pass must fetch nothing.
func TestImagePassStoresAllImagesThenConverges(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	if db == nil {
		t.Fatal("no database pool: TestMain did not open one")
	}
	enableImagePlaneForTest(t)
	if _, err := db.Exec(ctx, "DELETE FROM import_image_identities"); err != nil {
		t.Fatalf("clearing image identities: %v", err)
	}

	performer, err := dbtest.Factory().Performer().Create(ctx, models.PerformerCreateInput{Name: "Image Pass Performer"})
	if err != nil || performer == nil {
		t.Fatalf("creating performer: %v", err)
	}

	a, b := "https://img.test/a.jpg", "https://img.test/b.jpg"
	fetcher := &countedFetcher{
		calls:  map[string]int{},
		bodies: map[string][]byte{a: jpegForTest(t, 2, 3, 40), b: jpegForTest(t, 3, 2, 200)},
	}
	images := []SourceImage{
		{URL: a, Width: 2, Height: 3},
		{URL: b, Width: 3, Height: 2},
	}

	imp := NewImporter(nil, dbtest.Factory(), queries.New(db))
	imp.SetSource("stashdb.org")

	first := &EntityReport{}
	imp.syncImagesForEntity(ctx, fetcher, "performer", "perf-1", performer.ID, images, first)
	if first.ImagesStored != 2 {
		t.Fatalf("first pass stored %d images, want 2 (%+v)", first.ImagesStored, first)
	}
	if fetcher.calls[a] != 1 || fetcher.calls[b] != 1 {
		t.Fatalf("first pass fetch counts = %v, want one each", fetcher.calls)
	}
	linked, err := queries.New(db).GetPerformerImages(ctx, performer.ID)
	if err != nil || len(linked) != 2 {
		t.Fatalf("links after first pass = %d (%v), want 2", len(linked), err)
	}

	second := &EntityReport{}
	imp.syncImagesForEntity(ctx, fetcher, "performer", "perf-1", performer.ID, images, second)
	if fetcher.calls[a] != 1 || fetcher.calls[b] != 1 {
		t.Fatalf("second pass refetched known images: %v", fetcher.calls)
	}
	if second.ImagesStored != 0 {
		t.Fatalf("second pass stored %d images, want 0", second.ImagesStored)
	}
	if second.ImagesSkipped != 2 {
		t.Fatalf("second pass skipped %d images, want 2", second.ImagesSkipped)
	}
	linked, err = queries.New(db).GetPerformerImages(ctx, performer.ID)
	if err != nil || len(linked) != 2 {
		t.Fatalf("links after second pass = %d (%v), want 2", len(linked), err)
	}
}
