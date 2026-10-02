package api

import (
	"context"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/models"
)

func (r *queryResolver) QueryNotifications(ctx context.Context, input models.QueryNotificationsInput) (*models.QueryNotificationsResult, error) {
	return &models.QueryNotificationsResult{
		Input: input,
	}, nil
}

type queryNotificationsResolver struct{ *Resolver }

func (r *queryNotificationsResolver) Count(ctx context.Context, query *models.QueryNotificationsResult) (int, error) {
	// PER-ACCOUNT DATA BEHIND A READ ROLE. `queryNotifications` carries `@hasRole(READ)`, which is right for
	// a user with a session and wrong for an anonymous visitor, and the directive cannot tell them apart.
	// Unlike `findDrafts` there is no ownership filter downstream — the service returns whatever it is asked
	// for, so the ID passed here IS the answer. Refused rather than given a nil UUID, because
	// "notifications for nobody" is not a thing and an empty page would disclose that the account exists.
	currentUser := auth.GetCurrentUser(ctx)
	if currentUser == nil || !auth.IsRole(ctx, models.RoleEnumRead) {
		return 0, auth.ErrUnauthorized
	}

	unreadOnly := query.Input.UnreadOnly != nil && *query.Input.UnreadOnly
	return r.services.Notification().GetNotificationsCount(ctx, currentUser.ID, unreadOnly, query.Input.Type)
}

func (r *queryNotificationsResolver) Notifications(ctx context.Context, query *models.QueryNotificationsResult) ([]models.Notification, error) {
	// Same reasoning as Count above: per-account data behind a READ role, no ownership filter downstream.
	currentUser := auth.GetCurrentUser(ctx)
	if currentUser == nil || !auth.IsRole(ctx, models.RoleEnumRead) {
		return nil, auth.ErrUnauthorized
	}

	unreadOnly := query.Input.UnreadOnly != nil && *query.Input.UnreadOnly
	page := query.Input.Page
	perPage := query.Input.PerPage
	return r.services.Notification().GetNotifications(ctx, currentUser.ID, unreadOnly, page, perPage, query.Input.Type)
}

func (r *queryResolver) GetUnreadNotificationCount(ctx context.Context) (*models.UnreadNotificationCount, error) {
	// Same reasoning as the two above. An unread count is per-account and there is no filter downstream, so
	// this is a refusal rather than an empty count.
	currentUser := auth.GetCurrentUser(ctx)
	if currentUser == nil || !auth.IsRole(ctx, models.RoleEnumRead) {
		return nil, auth.ErrUnauthorized
	}

	return r.services.Notification().GetUnreadCounts(ctx, currentUser.ID)
}
