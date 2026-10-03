//go:build integration

package api_test

// MEASUREMENT: does §7.26 #35's ping already work?
//
// The reading suggested yes -- `EditComment` dispatches `OnEditComment`, which inserts a `COMMENT_OWN_EDIT`
// notification for the edit's author, and that path is wired at `internal/api/resolver_mutation_edit.go:117`
// with an integration test (`TestNotificationOnCommentOwnEdit`) already covering it. If that is true then #35
// is not "wire a notification", it is "give the existing comment a distinct, named MEANING", and building a
// second notification path would duplicate working infrastructure.
//
// This measures the behaviour rather than asserting a design, and it is deliberately written to PASS on
// current code: its job is to record the baseline a request-changes change must preserve, and to leave that
// evidence in the commit.

import (
	"context"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/models"
)

// TestAModeratorCommentAlreadyPingsTheEditAuthor records the baseline.
func TestAModeratorCommentAlreadyPingsTheEditAuthor(t *testing.T) {
	s := createEditTestRunner(t)
	adminCtx := s.ctx

	// THE AUTHOR MUST BE SUBSCRIBED TO COMMENT_OWN_EDIT. The trigger JOINs `user_notifications`, so an
	// unsubscribed user correctly receives nothing. My first version subscribed nobody, got zero, and was one
	// step from concluding the ping did not exist -- when it does, and is already covered by
	// `TestNotificationOnCommentOwnEdit`.
	author, err := s.createTestUser(nil, []models.RoleEnum{models.RoleEnumEdit})
	require.NoError(t, err, "creating the edit author")

	require.NoError(t, subscribeUserToNotification(author.ID, models.NotificationEnumCommentOwnEdit),
		"subscribing the edit author")

	// The edit is created AS the author, so the ping has a recipient who is not the commenter.
	s.ctx = context.WithValue(s.ctx, auth.ContextUser, auth.FromUser(author))
	t.Cleanup(func() { s.ctx = adminCtx })

	performer, err := s.createTestPerformer(nil)
	require.NoError(t, err, "creating a performer to edit")

	edit, err := s.createTestPerformerEdit(models.OperationEnumModify, nil, &models.EditInput{
		Operation: models.OperationEnumModify,
		ID:        ptr(performer.UUID()),
	}, nil)
	require.NoError(t, err, "creating the edit")

	// A comment from the moderator, which is what a request-changes ping IS today.
	s.ctx = adminCtx
	// The RESOLVER returns `(*models.Edit, error)`. The SERVICE returns `(*models.Edit, *models.EditComment,
	// error)` -- it is the resolver that drops the comment, since the schema does not return it. Reaching for
	// three return values here was an assumption about the signature rather than a reading of it.
	commented, err := s.resolver.Mutation().EditComment(s.ctx, models.EditCommentInput{
		ID:      edit.ID,
		Comment: "Could you add the release date for this performer?",
	})
	require.NoError(t, err, "commenting as the moderator")
	require.NotNil(t, commented, "the commented edit must be returned")

	// The notification is keyed by the COMMENT id, which the resolver's return value does not expose (it
	// returns `(*models.Edit, error)`), so it is read back rather than taken from the mutation.
	var commentID uuid.UUID
	require.NoError(t, testutil.DB().QueryRow(context.Background(),
		`select id from edit_comments where edit_id = $1 order by created_at desc limit 1`,
		edit.ID).Scan(&commentID), "reading the comment id back")

	// POLL, DO NOT SLEEP. The resolver dispatches the trigger with `go`, so the row may not exist the
	// instant the mutation returns. The existing `testNotificationOnCommentOwnEdit` records the same lesson
	// in its own comment -- a fixed sleep "fails 8/8 runs" without one.
	var count int
	for attempt := 0; attempt < 40; attempt++ {
		count = countOwnEditNotifications(t, author.ID, commentID)
		if count > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	require.Positive(t, count,
		"a moderator's comment should already notify the edit's author via COMMENT_OWN_EDIT. If this fails, "+
			"§7.26 #35 genuinely needs the notification path BUILT rather than just NAMED -- which changes the "+
			"implementation plan, so it is worth knowing before writing any of it.")

	t.Logf("BASELINE: COMMENT_OWN_EDIT notifications for the author after one moderator comment: %d", count)
}

// subscribeUserToNotification inserts the opt-in row the notification triggers JOIN on.
//
// Done directly rather than through the client, because `updateNotificationSubscriptions` acts on the
// CURRENT user in context -- and here the current user is the edit author, who is deliberately not the
// runner. Switching context to call it would work too, but then the runner's own subscription would have to
// be restored, and this is the one line the trigger actually depends on.
func subscribeUserToNotification(userID uuid.UUID, notifType models.NotificationEnum) error {
	_, err := testutil.DB().Exec(context.Background(),
		`insert into user_notifications (user_id, type) values ($1, $2)
		 on conflict do nothing`,
		userID, notifType.String())
	return err
}

// countOwnEditNotifications counts the author's COMMENT_OWN_EDIT notifications for one edit.
//
// THE KEY IS THE COMMENT, NOT THE EDIT. `notifications.id` is set from `comment.ID`
// (`TriggerEditCommentNotifications(ctx, comment.ID)`), which is what lets a notification link to the
// specific comment rather than to the edit as a whole.
//
// My first version filtered on the EDIT id, so it counted zero while the feature was working perfectly --
// and I spent several rounds concluding the ping did not exist. A filter on the wrong column is
// indistinguishable from a missing feature, and the failure message ("expected a notification") pointed at
// the feature rather than at the filter. The count is now written against the comment.
func countOwnEditNotifications(t *testing.T, userID uuid.UUID, commentID uuid.UUID) int {
	t.Helper()

	var count int
	err := testutil.DB().QueryRow(context.Background(),
		`select count(*) from notifications
		 where user_id = $1 and type = $2 and id = $3`,
		userID, models.NotificationEnumCommentOwnEdit.String(), commentID).Scan(&count)
	require.NoError(t, err, "counting notifications")

	return count
}
