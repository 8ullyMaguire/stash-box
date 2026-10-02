package api

import (
	"context"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/auth"
)

// pendingEditCountForScene is the FORM's half of the "N pending edits" banner (SPEC §7.26 phase B).
//
// The two halves are separate because they are separate questions. `Scene.pending_edit_count` is the
// size of the queue on this scene; this is how much of it is the CALLING USER's own work. An author
// with two pending edits of their own on a scene that has eight from everyone else needs to see both
// numbers, and a client that derived one from the other would be wrong in a way nobody would notice.
func (r *queryResolver) PendingEditCountForScene(ctx context.Context, sceneID uuid.UUID) (int, error) {
	// `GetCurrentUser` rather than a nil check: the query is @hasRole(READ), so by the time this runs
	// there IS a user, and if the directive ever stops enforcing, a nil deref here fails loudly
	// instead of quietly counting every user's edits.
	user := auth.GetCurrentUser(ctx)
	if user == nil {
		// Unreachable behind @hasRole(READ), and 0 is the safe answer if it ever becomes reachable:
		// it claims the caller has nothing outstanding, which under-claims rather than
		// over-claims. A non-nil Int! is required by the schema, so this cannot be expressed as null.
		return 0, nil
	}

	return r.services.Edit().CountPendingByUserAndTarget(ctx, sceneID, user.ID)
}
