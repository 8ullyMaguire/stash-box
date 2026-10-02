package api

import (
	"context"
	"time"

	"github.com/stashapp/stash-box/internal/dataloader"
	"github.com/stashapp/stash-box/internal/models"
)

type editCommentResolver struct{ *Resolver }

func (r *editCommentResolver) ID(ctx context.Context, obj *models.EditComment) (string, error) {
	return obj.ID.String(), nil
}

func (r *editCommentResolver) Comment(ctx context.Context, obj *models.EditComment) (string, error) {
	return obj.Text, nil
}

func (r *editCommentResolver) Date(ctx context.Context, obj *models.EditComment) (*time.Time, error) {
	return &obj.CreatedAt, nil
}

func (r *editCommentResolver) Updated(ctx context.Context, obj *models.EditComment) (*time.Time, error) {
	return obj.UpdatedAt, nil
}

func (r *editCommentResolver) Hidden(ctx context.Context, obj *models.EditComment) (bool, error) {
	return obj.IsHidden, nil
}

func (r *editCommentResolver) User(ctx context.Context, obj *models.EditComment) (*models.User, error) {
	if obj.UserID.UUID.IsNil() {
		return nil, nil
	}

	return dataloader.For(ctx).UserByID.Load(obj.UserID.UUID)
}

func (r *editCommentResolver) Edit(ctx context.Context, obj *models.EditComment) (*models.Edit, error) {
	return dataloader.For(ctx).EditByID.Load(obj.EditID)
}

// RejectReason exposes the #3 classification.
//
// The column is a nullable varchar and the enum is a Go type, so this parses rather than casts. An
// UNRECOGNISED value returns nil instead of an error: a row written by a newer instance (or by hand)
// must not make the whole comment unreadable to a client that does not know the reason. The comment text
// — which §7.26.4 calls the part that matters — is unaffected either way.
func (r *editCommentResolver) RejectReason(ctx context.Context, obj *models.EditComment) (*models.RejectReasonEnum, error) {
	if obj.RejectReason == nil {
		return nil, nil
	}

	reason := models.RejectReasonEnum(*obj.RejectReason)
	if !reason.IsValid() {
		return nil, nil
	}

	return &reason, nil
}
