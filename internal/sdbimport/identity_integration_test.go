//go:build integration

package sdbimport_test

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"

	dbtest "github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/sdbimport"
)

func identityStore(t *testing.T) *sdbimport.IdentityStore {
	t.Helper()
	db := dbtest.DB()
	if db == nil {
		t.Fatal("no database pool: TestMain did not open one")
	}
	if _, err := db.Exec(context.Background(), "DELETE FROM import_identities"); err != nil {
		t.Fatalf("clearing import_identities: %v", err)
	}
	return sdbimport.NewIdentityStore(queries.New(db))
}

// A source-qualified id binds to one local row and reads back. This is the property that makes the scene
// import repeatable: without it a second full walk creates every scene again.
func TestImportIdentityBindsAndReadsBack(t *testing.T) {
	ctx := context.Background()
	store := identityStore(t)
	srcID, localID := "scene-1", uuid.Must(uuid.NewV4())

	if err := store.Bind(ctx, "stashdb.org", "scene", srcID, localID); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	got, found, err := store.Find(ctx, "stashdb.org", "scene", srcID)
	if err != nil || !found {
		t.Fatalf("Find = (%v, %v, %v), want the bound id", got, found, err)
	}
	if got != localID {
		t.Fatalf("local id = %v, want %v", got, localID)
	}
}

// Two sources with the same upstream string must not collide. The source is part of the key.
func TestImportIdentityIsScopedToItsSource(t *testing.T) {
	ctx := context.Background()
	store := identityStore(t)
	shared := "performer-1"
	first, second := uuid.Must(uuid.NewV4()), uuid.Must(uuid.NewV4())

	if err := store.Bind(ctx, "stashdb.org", "performer", shared, first); err != nil {
		t.Fatal(err)
	}
	if err := store.Bind(ctx, "fansdb.cc", "performer", shared, second); err != nil {
		t.Fatal(err)
	}
	got, found, err := store.Find(ctx, "fansdb.cc", "performer", shared)
	if err != nil || !found || got != second {
		t.Fatalf("FansDB identity = (%v, %v, %v), want %v", got, found, err, second)
	}
	got, found, err = store.Find(ctx, "stashdb.org", "performer", shared)
	if err != nil || !found || got != first {
		t.Fatalf("StashDB identity = (%v, %v, %v), want %v", got, found, err, first)
	}
}

// One source cannot map two upstream ids onto the same local row: that would silently merge two records and
// make the second one invisible on every later run.
func TestImportIdentityRefusesTwoSourceIdsForOneLocalRow(t *testing.T) {
	ctx := context.Background()
	store := identityStore(t)
	localID := uuid.Must(uuid.NewV4())

	if err := store.Bind(ctx, "stashdb.org", "scene", "a", localID); err != nil {
		t.Fatal(err)
	}
	if err := store.Bind(ctx, "stashdb.org", "scene", "b", localID); err == nil {
		t.Fatal("two upstream ids were allowed to claim the same local row")
	}
}

// A repeat Bind is a no-op, not a new row. This is the convergence proof for a second identical run.
func TestImportIdentityBindIsIdempotent(t *testing.T) {
	ctx := context.Background()
	store := identityStore(t)
	localID := uuid.Must(uuid.NewV4())
	for n := 0; n < 3; n++ {
		if err := store.Bind(ctx, "stashdb.org", "tag", "same", localID); err != nil {
			t.Fatalf("Bind %d: %v", n, err)
		}
	}
	var count int
	if err := dbtest.DB().QueryRow(ctx, "SELECT count(*) FROM import_identities").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("rows after three binds = %d, want 1", count)
	}
}
