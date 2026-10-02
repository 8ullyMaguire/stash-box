//go:build integration

package edit_test

// The "N pending edits" banner, Phase B #2 (SPEC §7.26).
//
// The property under test is WHICH EDITS COUNT. A banner that over-counts is worse than none,
// because a number that is always too high teaches people to ignore it -- and this one is read on
// every entity page, so being wrong is being wrong constantly.
//
// The specific trap: `status = 'PENDING'` rather than `status <> 'REJECTED'`. An open-ended filter
// looks equivalent until someone cancels an edit, at which point the banner starts reporting
// cancelled work as pending and nobody can tell why it disagrees with the queue.

import (
	"context"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
)

// seedEdit writes one edit against a scene in a given status, authored by a given user (or by
// nobody when userID is nil).
//
// `edits.user_id` is NULLABLE with no default, and `edits` requires `created_at`/`updated_at`
// explicitly -- both read from information_schema rather than discovered by watching an insert fail.
func seedEdit(t *testing.T, sceneID uuid.UUID, userID *uuid.UUID, status string) uuid.UUID {
	t.Helper()
	ctx := context.Background()

	id := uuid.Must(uuid.NewV7())
	var uid any
	if userID != nil {
		uid = *userID
	}

	_, err := testutil.DB().Exec(ctx,
		`INSERT INTO edits (id, user_id, operation, target_type, status, created_at, updated_at)
		 VALUES ($1, $2, 'MODIFY', 'SCENE', $3, NOW(), NOW())`,
		id, uid, status)
	require.NoError(t, err)

	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO scene_edits (edit_id, scene_id) VALUES ($1, $2)`, id, sceneID)
	require.NoError(t, err)
	return id
}

// seedScene writes a scene and returns its id.
func seedScene(t *testing.T, title string) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := testutil.DB().Exec(context.Background(),
		`INSERT INTO scenes (id, title, created_at, updated_at) VALUES ($1, $2, NOW(), NOW())`,
		id, title)
	require.NoError(t, err)
	return id
}

// seedUser writes a user and returns its id.
//
// FIVE columns are NOT NULL with no default -- name, password_hash, email, api_key and
// last_api_call -- plus the two timestamps. All read from information_schema in ONE query, rather
// than found by watching an insert fail: the error names one column at a time, so a guessed fixture
// shape costs a round trip per missing column. I paid that twice (password_hash, then
// last_api_call) before reading the schema instead of the failures.
//
// The values are opaque. Nothing here authenticates; it only needs `edits.user_id` to point at
// something real.
func seedUser(t *testing.T, suffix string) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := testutil.DB().Exec(context.Background(),
		`INSERT INTO users (id, name, password_hash, email, api_key, last_api_call, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, NOW(), NOW())`,
		id,
		"Pending Banner "+suffix,
		"not-a-real-hash-"+suffix,
		suffix+"@example.com",
		"not-a-real-key-"+suffix,
		time.Now())
	require.NoError(t, err)
	return id
}

func countForScene(t *testing.T, sceneID uuid.UUID) int {
	t.Helper()
	db := testutil.DB()
	require.NotNil(t, db, "testutil.DB() is nil: this test must run under TestWithDatabase")
	n, err := testutil.Factory().Edit().CountPendingForScene(context.Background(), sceneID)
	require.NoError(t, err)
	return n
}

// THE CORE PROPERTY: only PENDING counts.
//
// This is the whole reason the query says `status = 'PENDING'`. Every non-pending status is seeded
// here, so a filter that ever widens to `status <> 'REJECTED'` has a row to catch it.
func TestOnlyPendingEditsAreCounted(t *testing.T) {
	scene := seedScene(t, "Only Pending")

	for _, status := range []string{"REJECTED", "APPLIED", "CANCELED", "DUPLICATE"} {
		seedEdit(t, scene, nil, status)
	}

	assert.Equal(t, 0, countForScene(t, scene),
		"an entity with no PENDING edits must report 0, whatever else is in the queue")

	seedEdit(t, scene, nil, "PENDING")
	assert.Equal(t, 1, countForScene(t, scene),
		"exactly the PENDING edit counts")
}

// Counts are per-entity, not global. Two scenes each with their own edits must not see each other's.
func TestTheCountIsPerEntityNotGlobal(t *testing.T) {
	busy := seedScene(t, "Busy Scene")
	quiet := seedScene(t, "Quiet Scene")

	seedEdit(t, busy, nil, "PENDING")
	seedEdit(t, busy, nil, "PENDING")
	seedEdit(t, quiet, nil, "REJECTED")

	assert.Equal(t, 2, countForScene(t, busy))
	assert.Equal(t, 0, countForScene(t, quiet),
		"an edit on another scene must not appear on this one's banner")
}

// An edit authored by nobody still counts toward the QUEUE. It is work somebody submitted; the
// entity page asks how much work is queued, not who did it.
func TestAnAuthorlessEditStillCountsTowardTheQueue(t *testing.T) {
	scene := seedScene(t, "Authorless Pending")
	seedEdit(t, scene, nil, "PENDING")

	assert.Equal(t, 1, countForScene(t, scene),
		"an edit with no user_id is still queued work and belongs on the queue banner")
}

// THE FORM'S HALF, which is a different number and must not be derived from the queue count.
func TestTheAuthorsOwnCountIsSeparateFromTheQueueCount(t *testing.T) {
	scene := seedScene(t, "Two Authors")
	mine := seedUser(t, "mine")
	theirs := seedUser(t, "theirs")

	seedEdit(t, scene, &mine, "PENDING")
	seedEdit(t, scene, &mine, "PENDING")
	seedEdit(t, scene, &theirs, "PENDING")

	// An author with 2 of the 3 queued edits needs to see that, and needs it to be DIFFERENT from
	// the queue count -- conflating them is the bug that would make the banner useless to exactly
	// the person it is warning.
	own, err := testutil.Factory().Edit().CountPendingByUserAndTarget(context.Background(), scene, mine)
	require.NoError(t, err)
	assert.Equal(t, 2, own, "the author sees only their own outstanding edits")
	assert.Equal(t, 3, countForScene(t, scene), "and the queue count still sees everyone's")

	other, err := testutil.Factory().Edit().CountPendingByUserAndTarget(context.Background(), scene, theirs)
	require.NoError(t, err)
	assert.Equal(t, 1, other)
}

// A cancelled edit of the author's own stops counting against them, which is the point: the banner
// tells you what you still owe, and a cancelled edit is no longer owed.
func TestACancelledOwnEditStopsCounting(t *testing.T) {
	scene := seedScene(t, "Cancelled Own")
	mine := seedUser(t, "cancelled")

	seedEdit(t, scene, &mine, "PENDING")
	seedEdit(t, scene, &mine, "CANCELED")

	own, err := testutil.Factory().Edit().CountPendingByUserAndTarget(context.Background(), scene, mine)
	require.NoError(t, err)
	assert.Equal(t, 1, own, "a cancelled edit is no longer outstanding work")
}

// The other three entity types, so the banner is not scene-only. One test rather than four: the
// queries are four copies of one shape, and the property under test is that all four exist and
// count the same way.
func TestEveryEditableEntityTypeHasABanner(t *testing.T) {
	ctx := context.Background()
	svc := testutil.Factory().Edit()

	performer := uuid.Must(uuid.NewV7())
	_, err := testutil.DB().Exec(ctx,
		`INSERT INTO performers (id, name, created_at, updated_at) VALUES ($1, $2, NOW(), NOW())`,
		performer, "Banner Performer")
	require.NoError(t, err)

	studio := uuid.Must(uuid.NewV7())
	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO studios (id, name, created_at, updated_at) VALUES ($1, $2, NOW(), NOW())`,
		studio, "Banner Studio")
	require.NoError(t, err)

	tag := uuid.Must(uuid.NewV7())
	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO tags (id, name, created_at, updated_at) VALUES ($1, $2, NOW(), NOW())`,
		tag, "Banner Tag")
	require.NoError(t, err)

	// One pending edit per type, each on its own target.
	performerEdit := uuid.Must(uuid.NewV7())
	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO edits (id, operation, target_type, status, created_at, updated_at)
		 VALUES ($1, 'MODIFY', 'PERFORMER', 'PENDING', NOW(), NOW())`, performerEdit)
	require.NoError(t, err)
	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO performer_edits (edit_id, performer_id) VALUES ($1, $2)`, performerEdit, performer)
	require.NoError(t, err)

	studioEdit := uuid.Must(uuid.NewV7())
	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO edits (id, operation, target_type, status, created_at, updated_at)
		 VALUES ($1, 'MODIFY', 'STUDIO', 'PENDING', NOW(), NOW())`, studioEdit)
	require.NoError(t, err)
	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO studio_edits (edit_id, studio_id) VALUES ($1, $2)`, studioEdit, studio)
	require.NoError(t, err)

	tagEdit := uuid.Must(uuid.NewV7())
	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO edits (id, operation, target_type, status, created_at, updated_at)
		 VALUES ($1, 'MODIFY', 'TAG', 'PENDING', NOW(), NOW())`, tagEdit)
	require.NoError(t, err)
	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO tag_edits (edit_id, tag_id) VALUES ($1, $2)`, tagEdit, tag)
	require.NoError(t, err)

	p, err := svc.CountPendingForPerformer(ctx, performer)
	require.NoError(t, err)
	assert.Equal(t, 1, p, "a performer carries the banner")

	s, err := svc.CountPendingForStudio(ctx, studio)
	require.NoError(t, err)
	assert.Equal(t, 1, s, "a studio carries the banner")

	g, err := svc.CountPendingForTag(ctx, tag)
	require.NoError(t, err)
	assert.Equal(t, 1, g, "a tag carries the banner")
}

// An entity with no edits at all reports 0 rather than erroring. A banner that fails to resolve is
// worse than one that says nothing is queued.
func TestAnEntityWithNoEditsReportsZero(t *testing.T) {
	scene := seedScene(t, "No Edits At All")
	assert.Equal(t, 0, countForScene(t, scene))
}
