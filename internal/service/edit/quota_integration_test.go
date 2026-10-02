//go:build integration

package edit_test

// The remaining-update quota (SPEC §7.26 #17, phase B).
//
// The property under test is the ARITHMETIC AND ITS HONESTY, not the counting -- the count is a
// plain filtered `count(*)` and `TestOnlyPendingEditsAreCounted` already pins what counts.
//
// Three things here are decisions rather than implementation, and each would be easy to get wrong:
//
//  1. UNLIMITED IS THE DEFAULT, so an instance that never configures this behaves exactly as it did
//     before the setting existed. The alternative default -- 0 meaning "nothing allowed" -- is the
//     failure this design exists to avoid.
//  2. `remaining` goes NEGATIVE when the author is over the cap. Clamped at zero it would be
//     indistinguishable from being exactly at the line, and a client would say "you have none left"
//     instead of "you are two over".
//  3. REPORTED, NOT ENFORCED. Nothing refuses a submission. That is asserted by the absence of any
//     error from the count path even when the author is far over a small cap.

import (
	"context"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/service/edit"
)

// setQuota points the package config at a cap for the duration of one test.
//
// Restored with `t.Cleanup`, because `config.C` is package-level global state: a test that set it and
// did not put it back would silently change every test that runs after it, and the failure would
// land in a file nobody was looking at.
func setQuota(t *testing.T, n int) {
	t.Helper()
	previous := config.C.EditPendingQuota
	config.C.EditPendingQuota = n
	t.Cleanup(func() { config.C.EditPendingQuota = previous })
}

// seedAuthor writes a user. See the sibling file for why all five NOT NULL columns are supplied.
func seedAuthor(t *testing.T, suffix string) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := testutil.DB().Exec(context.Background(),
		`INSERT INTO users (id, name, password_hash, email, api_key, last_api_call, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, NOW(), NOW())`,
		id,
		"Quota Author "+suffix,
		"not-a-real-hash-"+suffix,
		suffix+"@example.com",
		"not-a-real-key-"+suffix,
		time.Now())
	require.NoError(t, err)
	return id
}

// quotaFor returns the real service type rather than an anonymous struct with the same fields.
//
// My first version destructured into an anonymous struct, which meant restating the field order by
// hand -- a positional copy is exactly where a renamed field would slip through as a silently
// wrong assertion. Naming the type means a rename breaks the build instead.
func quotaFor(t *testing.T, userID uuid.UUID) *edit.PendingEditQuota {
	t.Helper()
	db := testutil.DB()
	require.NotNil(t, db, "testutil.DB() is nil: this test must run under TestWithDatabase")

	q, err := testutil.Factory().Edit().GetPendingEditQuota(context.Background(), userID)
	require.NoError(t, err)
	return q
}

// The default state: no cap configured, so nothing is limited and remaining is 0 rather than some
// large number a client might display as a boundary.
func TestAnUnconfiguredQuotaIsUnlimited(t *testing.T) {
	setQuota(t, 0)
	author := seedAuthor(t, "unlimited")

	q := quotaFor(t, author)
	assert.False(t, q.Limited, "0 means unlimited, so a client shows nothing")
	assert.Equal(t, 0, q.Limit)
	assert.Equal(t, 0, q.Remaining,
		"unlimited reports 0 remaining with limited=false -- a client must check limited first, "+
			"because 0 alone is indistinguishable from 'no headroom'")
	assert.Equal(t, 0, q.Pending)
}

// Headroom under a cap, and it counts across every entity type.
func TestRemainingHeadroomIsLimitMinusPending(t *testing.T) {
	setQuota(t, 5)
	author := seedAuthor(t, "headroom")
	scene := seedScene(t, "Quota Scene")

	seedEdit(t, scene, &author, "PENDING")
	seedEdit(t, scene, &author, "PENDING")

	q := quotaFor(t, author)
	assert.True(t, q.Limited)
	assert.Equal(t, 5, q.Limit)
	assert.Equal(t, 2, q.Pending)
	assert.Equal(t, 3, q.Remaining)
}

// THE HONESTY PROPERTY: over the cap is reported as a NEGATIVE number, not clamped to zero.
//
// Clamped, `remaining == 0` would be indistinguishable from being exactly at the line, and a client
// would tell an author two over the limit that they have none left -- which is both wrong and the
// thing that makes people distrust the number.
func TestBeingOverTheCapReportsNegativeRemaining(t *testing.T) {
	setQuota(t, 2)
	author := seedAuthor(t, "over")
	scene := seedScene(t, "Over Quota")

	for i := 0; i < 5; i++ {
		seedEdit(t, scene, &author, "PENDING")
	}

	q := quotaFor(t, author)
	assert.Equal(t, 5, q.Pending)
	assert.Equal(t, 2, q.Limit)
	assert.Equal(t, -3, q.Remaining,
		"over the cap is a negative number, so a client can say 'you are 3 over' and a caller "+
			"comparing remaining > 0 does not mistake being over the line for being at it")
}

// REPORTED, NOT ENFORCED. Over the cap by three and the call still succeeds -- the whole point.
//
// If enforcement ever arrives, this test is what should fail, and the failure should be a DELIBERATE
// one: it means someone added a refusal path and needs to decide whether that is acceptable to
// existing clients.
func TestExceedingTheQuotaIsReportedNotRefused(t *testing.T) {
	setQuota(t, 1)
	author := seedAuthor(t, "notrefused")
	scene := seedScene(t, "Not Refused")

	for i := 0; i < 4; i++ {
		seedEdit(t, scene, &author, "PENDING")
	}

	q := quotaFor(t, author)
	assert.Equal(t, 4, q.Pending, "the author is well over a cap of 1")
	assert.Equal(t, -3, q.Remaining)
	// No error. Nothing here refuses anything.
}

// A NEGATIVE configured quota means unlimited, not "nothing allowed" -- the fail-safe direction.
//
// An operator who typos `-1` into their yaml must not produce an instance that refuses every
// contribution, because that failure lands on contributors rather than on whoever wrote the file.
func TestANegativeConfiguredQuotaMeansUnlimited(t *testing.T) {
	setQuota(t, -1)
	author := seedAuthor(t, "negative")

	q := quotaFor(t, author)
	assert.False(t, q.Limited,
		"a negative quota is a typo, not a policy: it clamps to 0 = unlimited rather than to a "+
			"state that refuses everything")
	assert.Equal(t, 0, q.Limit)
}

// Non-pending statuses do not consume headroom. An author who had three edits rejected still has
// three slots, which is the point of counting pending rather than all-time.
func TestOnlyPendingEditsConsumeHeadroom(t *testing.T) {
	setQuota(t, 3)
	author := seedAuthor(t, "mixed")
	scene := seedScene(t, "Mixed Statuses")

	seedEdit(t, scene, &author, "PENDING")
	seedEdit(t, scene, &author, "REJECTED")
	seedEdit(t, scene, &author, "APPLIED")
	seedEdit(t, scene, &author, "CANCELED")

	q := quotaFor(t, author)
	assert.Equal(t, 1, q.Pending,
		"only PENDING consumes headroom; a rejected edit must not cost the author a slot")
	assert.Equal(t, 2, q.Remaining)
}

// The count spans every entity type, which is the design decision that keeps this one number rather
// than four. A performer edit consumes the same headroom as a scene edit.
func TestTheQuotaSpansEveryEntityType(t *testing.T) {
	setQuota(t, 4)
	author := seedAuthor(t, "crosses")
	scene := seedScene(t, "Cross Type")

	performer := uuid.Must(uuid.NewV7())
	_, err := testutil.DB().Exec(context.Background(),
		`INSERT INTO performers (id, name, created_at, updated_at) VALUES ($1, $2, NOW(), NOW())`,
		performer, "Quota Performer")
	require.NoError(t, err)

	// One scene edit and one performer edit, both pending.
	seedEdit(t, scene, &author, "PENDING")

	perfEdit := uuid.Must(uuid.NewV7())
	_, err = testutil.DB().Exec(context.Background(),
		`INSERT INTO edits (id, user_id, operation, target_type, status, created_at, updated_at)
		 VALUES ($1, $2, 'MODIFY', 'PERFORMER', 'PENDING', NOW(), NOW())`,
		perfEdit, author)
	require.NoError(t, err)
	_, err = testutil.DB().Exec(context.Background(),
		`INSERT INTO performer_edits (edit_id, performer_id) VALUES ($1, $2)`, perfEdit, performer)
	require.NoError(t, err)

	q := quotaFor(t, author)
	assert.Equal(t, 2, q.Pending,
		"a performer edit consumes the same headroom as a scene edit -- one cap, not four")
	assert.Equal(t, 2, q.Remaining)
}

// Two authors do not share a quota. This is the property that would break if the count were a global
// one, and it is worth asserting because a global count is an easy mistake to make and looks fine
// until an instance has contributors.
func TestTheQuotaIsPerAuthorNotGlobal(t *testing.T) {
	setQuota(t, 2)
	mine := seedAuthor(t, "permine")
	theirs := seedAuthor(t, "pertheirs")
	scene := seedScene(t, "Shared Scene")

	// Three of the author's five edits, so a global count would report 3 for everyone.
	for i := 0; i < 3; i++ {
		seedEdit(t, scene, &mine, "PENDING")
	}
	seedEdit(t, scene, &theirs, "PENDING")

	assert.Equal(t, 3, quotaFor(t, mine).Pending)
	assert.Equal(t, 1, quotaFor(t, theirs).Pending,
		"another author's outstanding work must not consume this author's headroom")
	assert.Equal(t, -1, quotaFor(t, mine).Remaining)
	assert.Equal(t, 1, quotaFor(t, theirs).Remaining)
}
