package api

import (
	"context"

	"github.com/gofrs/uuid"
	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/models"
)

func (r *queryResolver) FindDrafts(ctx context.Context) ([]models.Draft, error) {
	// `@hasRole(READ)` IS NOT SUFFICIENT FOR THIS QUERY, and enabling public access is what made that visible.
	//
	// Drafts are PRIVATE: this returns the CURRENT user's drafts, and the query is labelled READ because its
	// sibling reads metadata. With `public_access` on, an anonymous request clears the directive and arrives
	// here, where `GetCurrentUser` is nil — a panic, or worse, a zero UUID that returns somebody else's
	// drafts. "My drafts" for someone who is not logged in has no answer, and the honest one is not "none of
	// yours" but "not authorized"; an empty list would disclose that the instance HAS drafts at all.
	//
	// The test is `IsRole(ctx, READ)` rather than "is there a user", because the directive that let the
	// request through asked exactly that. Agreeing with the gate is the point: a check that could disagree
	// with it would eventually do so.
	user := auth.GetCurrentUser(ctx)
	if user == nil || !auth.IsRole(ctx, models.RoleEnumRead) {
		return nil, auth.ErrUnauthorized
	}

	return r.services.Draft().FindByUser(ctx, user.ID)
}

func (r *queryResolver) FindDraft(ctx context.Context, id uuid.UUID) (*models.Draft, error) {
	draft, err := r.services.Draft().FindByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if draft == nil {
		return nil, nil
	}

	// ANONYMOUS IS REFUSED BY RETURNING nil, NOT BY AN ERROR, and that is deliberate: the existing
	// "not yours looks like not found" behaviour is exactly right for a stranger. Erroring would confirm
	// that a draft with that ID exists, which is a disclosure an anonymous visitor should not get. The only
	// thing that was wrong was the nil dereference on the way to that answer.
	user := auth.GetCurrentUser(ctx)
	if user == nil || user.ID != draft.UserID {
		return nil, nil
	}

	return draft, nil
}
