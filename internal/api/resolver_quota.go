package api

import (
	"context"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/models"
)

// PendingEditQuota reports the calling author's remaining update headroom (SPEC §7.26 #17).
//
// It reports and does NOT enforce, and that is the decision the field exists to make visible. The
// reasoning is on the schema field and in `edit.PendingEditQuota`; the short version is that a hard
// block on a cap which did not exist until this shipped breaks working clients on upgrade, so the
// server's answer is to tell the truth about headroom and let a client warn.
func (r *queryResolver) PendingEditQuota(ctx context.Context) (*models.PendingEditQuota, error) {
	// `GetCurrentUser` rather than a nil check: the query is @hasRole(READ), so a user exists by the
	// time this runs. If the directive ever stops enforcing, the nil branch below fails SAFE -- an
	// unlimited quota rather than a panic -- and a nil deref would be the loud failure, which is
	// worse here: the endpoint is read-only and a panic is a 500 on a page a user is reading.
	user := auth.GetCurrentUser(ctx)
	if user == nil {
		// Unreachable behind @hasRole(READ). Unlimited is the safe answer because it under-claims:
		// it tells the caller nothing is capped, which is the direction that does not stop somebody
		// contributing.
		return &models.PendingEditQuota{Pending: 0, Limit: 0, Remaining: 0, Limited: false}, nil
	}

	quota, err := r.services.Edit().GetPendingEditQuota(ctx, user.ID)
	if err != nil {
		return nil, err
	}

	return &models.PendingEditQuota{
		Pending:   quota.Pending,
		Limit:     quota.Limit,
		Remaining: quota.Remaining,
		Limited:   quota.Limited,
	}, nil
}
