package api

import (
	"context"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/models"
)

// UpdateSceneDraft rewrites one of the caller's own scene drafts, for autosave.
//
// NO OWNERSHIP CHECK HERE, and that is deliberate rather than an omission. The service's UPDATE carries
// `user_id` in its WHERE clause, so the database refuses to touch a row the caller does not own. A
// Go-side check on top would be belt-and-braces that can also disagree with the real rule, and
// autosave is the one write path that fires with nobody watching -- so the guarantee belongs where it
// cannot be skipped.
//
// The service reads the user from the context itself rather than taking one as an argument, so the id
// in the SQL predicate is the authenticated one and not anything a caller could supply.
func (r *mutationResolver) UpdateSceneDraft(ctx context.Context, id uuid.UUID, input models.SceneDraftInput) (*models.DraftSubmissionStatus, error) {
	// Fingerprint inputs are filtered for MD5 exactly as SubmitScene does, so an autosave and a
	// submit of the same form store byte-identical payloads. Diverging here would mean a restored
	// draft that the submit path reads differently.
	input.Fingerprints = filterMD5FingerprintInputs(input.Fingerprints)

	return r.services.Draft().UpdateSceneDraft(ctx, id, input)
}
