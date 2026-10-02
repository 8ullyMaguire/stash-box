//go:build integration

package draft_test

// The autosave write path (SPEC §7.26 phase B, "local autosave").
//
// Drafts already existed: table, submit mutations, read queries, expiry sweep. What was MISSING is
// the part that makes drafts an autosave target rather than a submission -- a way to rewrite ONE draft
// in place. `SubmitScene` always minted a fresh UUID and ignored `input.id`, so a client saving every
// thirty seconds would leave a trail of near-identical rows and `findDrafts` would return a form's
// worth of stale duplicates.
//
// The properties under test are each a way the obvious implementation is wrong:
//
//  1. AN UPDATE STAYS THE SAME DRAFT. Same id, one row. The whole feature.
//  2. `created_at` DOES NOT MOVE. It is when the draft was started and what `DraftTimeLimit` measures
//     from, so bumping it on every save silently extends a draft's life indefinitely.
//  3. YOU CANNOT REWRITE SOMEBODY ELSE'S DRAFT, and the guarantee is in the SQL predicate rather than
//     a caller-side check.
//  4. AN UPDATE OF A GONE DRAFT IS NOT AN ERROR. A client whose draft was swept mid-session gets a
//     working draft back, not a failure.
//
// There is deliberately no last-saved timestamp. `ALTER TABLE drafts` is the one statement sqlc cannot
// resolve in this schema, and the column would block `sqlc generate` and therefore the build. The cost
// is a missing nicety; `created_at` staying put is the property that keeps the retention sweep working,
// and that is what is asserted directly below.

import (
	"context"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/models"
)

// seedUser writes a user row and returns the context that authenticates as them.
//
// The five NOT NULL columns on `users` (name, password_hash, email, api_key, last_api_call) are given
// opaque values -- this test never authenticates, it only needs a real row to own drafts with.
func seedUser(t *testing.T, suffix string) *auth.AuthUser {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := testutil.DB().Exec(context.Background(),
		`INSERT INTO users (id, name, password_hash, email, api_key, last_api_call, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, NOW(), NOW())`,
		id,
		"Autosave "+suffix,
		"not-a-real-hash-"+suffix,
		suffix+"@example.com",
		"not-a-real-key-"+suffix,
		time.Now())
	require.NoError(t, err)
	return &auth.AuthUser{ID: id, Name: "Autosave " + suffix}
}

// as returns a context authenticated as the given user, which is the only thing
// `auth.GetCurrentUser` reads. Built here rather than via a helper because the auth package exports
// the context key but no setter, and a test-local helper keeps the production surface unchanged for a
// testing convenience.
func as(user *auth.AuthUser) context.Context {
	return context.WithValue(context.Background(), auth.ContextUser, user)
}

// draftRow reads the raw row, bypassing the service, so these assertions are about what is actually
// STORED rather than about what a converter chose to expose. A test that goes through the same
// converter the code uses cannot catch a converter that drops a field.
func draftRow(t *testing.T, id uuid.UUID) (data string, created *time.Time) {
	t.Helper()
	var d string
	var c *time.Time
	err := testutil.DB().QueryRow(context.Background(),
		`SELECT data::TEXT, created_at FROM drafts WHERE id = $1`, id).
		Scan(&d, &c)
	require.NoError(t, err)
	return d, c
}

func countDrafts(t *testing.T, userID uuid.UUID) int {
	t.Helper()
	var n int
	require.NoError(t, testutil.DB().QueryRow(context.Background(),
		`SELECT count(*) FROM drafts WHERE user_id = $1`, userID).Scan(&n))
	return n
}

func submitScene(t *testing.T, user *auth.AuthUser, title string) *models.DraftSubmissionStatus {
	t.Helper()
	status, err := testutil.Factory().Draft().SubmitScene(as(user), models.SceneDraftInput{
		Title:        &title,
		Performers:   []models.DraftEntityInput{},
		Fingerprints: []models.FingerprintInput{},
	}, nil)
	require.NoError(t, err)
	require.NotNil(t, status)
	require.NotNil(t, status.ID)
	return status
}

func updateScene(t *testing.T, user *auth.AuthUser, id uuid.UUID, title string) *models.DraftSubmissionStatus {
	t.Helper()
	status, err := testutil.Factory().Draft().UpdateSceneDraft(as(user), id, models.SceneDraftInput{
		Title:        &title,
		Performers:   []models.DraftEntityInput{},
		Fingerprints: []models.FingerprintInput{},
	})
	require.NoError(t, err)
	return status
}

// THE FEATURE. Saving the same draft twice yields ONE row with the same id.
//
// Before the upsert, `SubmitScene` minted a new UUID every call and ignored `input.id`, so this
// produced two rows and `findDrafts` returned both: a form open an hour listing the same scene a dozen
// times over.
func TestSavingTheSameDraftTwiceUpdatesItInPlace(t *testing.T) {
	user := seedUser(t, "inplace")
	first := submitScene(t, user, "Autosaved Scene")

	updateScene(t, user, *first.ID, "Autosaved Scene, edited")

	assert.Equal(t, 1, countDrafts(t, user.ID),
		"an autosave rewrites its draft; it must not leave a second row behind")

	// The CONTENT is the new content, not a merge and not a no-op.
	data, _ := draftRow(t, *first.ID)
	assert.Contains(t, data, "edited", "the stored payload is the latest save")

	// The id is unchanged, which is what lets a client keep sending the same one.
	drafts, err := testutil.Factory().Draft().FindByUser(as(user), user.ID)
	require.NoError(t, err)
	require.Len(t, drafts, 1)
	assert.Equal(t, *first.ID, drafts[0].ID)
}

// `created_at` IS WHEN THE DRAFT STARTED, and must not move on a save.
//
// The subtle one. `DeleteExpiredDrafts` filters on `created_at` and `Draft.expires` is computed from
// it. If a save bumped it, a draft could be saved forever and never expire -- so the feature would
// silently disable the retention policy that exists to clean up abandoned drafts. Autosave is exactly
// the case where a draft is touched repeatedly for a long time, so this is not hypothetical.
func TestSavingDoesNotExtendTheDraftsLife(t *testing.T) {
	user := seedUser(t, "life")
	first := submitScene(t, user, "Long Lived")

	_, createdBefore := draftRow(t, *first.ID)
	require.NotNil(t, createdBefore)

	// The sleep is what makes this a test rather than a tautology. Without a gap between the two
	// reads, `created_at` would be equal simply because the column has TIMESTAMP's one-second
	// resolution, and the assertion below would pass even if the UPDATE set it to now(). A gate that
	// cannot be made to fail is decoration, and this one would have been exactly that.
	time.Sleep(1100 * time.Millisecond)

	updateScene(t, user, *first.ID, "Long Lived, saved again")

	_, createdAfter := draftRow(t, *first.ID)
	require.NotNil(t, createdAfter)
	assert.Equal(t, createdBefore.UTC(), createdAfter.UTC(),
		"created_at is when the draft was STARTED; bumping it on save would let a repeatedly-saved "+
			"draft outlive DraftTimeLimit forever, because the expiry sweep keys on this column")
}

// THE SECURITY PROPERTY, AND IT LIVES IN THE PREDICATE.
//
// Autosave writes on a timer with no human confirming anything, so it is the one write path here that
// nobody is watching when it runs. The resolver deliberately does no ownership check, so this asserts
// the guarantee the DATABASE provides: the row cannot be rewritten by anyone but its owner, which
// holds even if a caller's check is missing or wrong.
func TestADraftCannotBeRewrittenByAnotherUser(t *testing.T) {
	owner := seedUser(t, "owner")
	intruder := seedUser(t, "intruder")
	victimDraft := submitScene(t, owner, "Victim Draft")

	updateScene(t, intruder, *victimDraft.ID, "HIJACKED")

	data, _ := draftRow(t, *victimDraft.ID)
	assert.NotContains(t, data, "HIJACKED", "another user's draft is untouched")
	assert.Contains(t, data, "Victim Draft")

	// And the intruder ends up with exactly one draft: their own new one. They are not left holding
	// the id they asked for, so a client that guessed an id keeps working and cannot tell a real id
	// from a fake one by the response.
	assert.Equal(t, 1, countDrafts(t, intruder.ID),
		"the intruder gets a draft of their own rather than an error, and never a second handle on "+
			"the victim's")
}

// AN UPDATE TO A DRAFT THAT NO LONGER EXISTS IS NOT A FAILURE.
//
// The realistic path: a client has a draft open, the expiry sweep runs, the client autosaves anyway.
// Erroring there would break autosave mid-edit for a reason the user cannot see or do anything about.
// A working draft to carry on with is what lets the client continue.
func TestUpdatingAVanishedDraftYieldsAFreshOne(t *testing.T) {
	user := seedUser(t, "vanished")
	gone := uuid.Must(uuid.NewV7())

	status := updateScene(t, user, gone, "Resurrected")

	require.NotNil(t, status, "a draft the sweep already removed is not an error to autosave over")
	require.NotNil(t, status.ID)
	assert.NotEqual(t, gone, status.ID, "a NEW draft, so the client has something to keep saving")
	assert.Equal(t, 1, countDrafts(t, user.ID))
}

// A draft nobody owns at all -- an id that was never a draft -- behaves the same as a vanished one,
// so there is no probe that distinguishes "exists" from "does not exist".
func TestAnUnknownDraftIdYieldsAFreshOne(t *testing.T) {
	user := seedUser(t, "unknown")
	neverExisted := uuid.Must(uuid.NewV7())

	status := updateScene(t, user, neverExisted, "Brand New")

	require.NotNil(t, status)
	require.NotNil(t, status.ID)
	assert.NotEqual(t, neverExisted, status.ID)
	assert.Equal(t, 1, countDrafts(t, user.ID))
}
