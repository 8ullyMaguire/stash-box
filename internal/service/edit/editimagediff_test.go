//go:build integration

package edit_test

// The image membership diff, and the conflicts it finds that the scalar pass cannot.
//
// WHY THIS EXISTS ALONGSIDE THE SCALAR STALENESS. The scalar analysis deliberately skips
// `added_*` / `removed_*` (see `isEntityStateField` in internal/api) because there is no "current
// added_urls" to compare. Image membership is the one relationship where a CURRENT value genuinely
// exists — the entity has a set of image ids right now — so the three-way comparison is well defined
// here, and an image-only edit is otherwise incapable of ever being reported as stale.

import (
	"encoding/json"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/service/edit"
)

// imageEdit builds an edit whose payload proposes adding and removing specific images.
func imageEdit(t *testing.T, added, removed []uuid.UUID) *models.Edit {
	t.Helper()
	payload := map[string]any{
		"added_images":   added,
		"removed_images": removed,
	}
	raw, err := json.Marshal(payload)
	require.NoError(t, err)

	wrapper, err := json.Marshal(map[string]json.RawMessage{"new_data": raw})
	require.NoError(t, err)
	return &models.Edit{TargetType: "scene", Operation: "MODIFY", Data: wrapper}
}

func ids(t *testing.T, n int) []uuid.UUID {
	t.Helper()
	out := make([]uuid.UUID, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, uuid.Must(uuid.NewV7()))
	}
	return out
}

func contains(list []uuid.UUID, want uuid.UUID) bool {
	for _, id := range list {
		if id == want {
			return true
		}
	}
	return false
}

// ---- the plain case: an edit that adds and removes, against an unchanged entity

func TestTheImageDiffReportsWhatTheEditAddsAndRemoves(t *testing.T) {
	add := ids(t, 1)
	drop := ids(t, 1)

	// The removed image must be IN the current set, or the "already gone" bucket fires and this
	// test asserts the wrong thing. My first version passed fresh ids and then asserted
	// RemovedAlreadyGone was empty, which contradicted its own setup.
	current := append(ids(t, 2), drop[0])

	d, err := edit.ImageDiffFor(imageEdit(t, add, drop), current)
	require.NoError(t, err)

	assert.False(t, d.Unchanged)
	assert.True(t, contains(d.Added, add[0]))
	assert.True(t, contains(d.Removed, drop[0]))
	assert.Empty(t, d.AlreadyPresent, "the entity does not have the image being added")
	assert.Empty(t, d.RemovedAlreadyGone, "the entity still has the image being removed")
}

// An edit with no image change says so, rather than reporting an empty diff as meaningful.
func TestAnEditWithNoImageChangeIsUnchanged(t *testing.T) {
	d, err := edit.ImageDiffFor(imageEdit(t, nil, nil), ids(t, 3))
	require.NoError(t, err)

	assert.True(t, d.Unchanged)
	assert.False(t, d.Any())
	assert.Equal(t, []string{"changes no images"}, d.Describes())
}

// ---- the case the scalar pass cannot reach

// THE CENTRAL CASE. The edit proposes adding image X. Since it was written, the entity has gained X
// on its own. Applying the edit is a no-op that would still show as a change, and the author was
// looking at a different set than the one in front of them.
//
// This is invisible to the scalar staleness analysis, which skips added_*/removed_* by design.
func TestAnImageTheEditAddsButTheEntityAlreadyHasIsReportedAsOvertaken(t *testing.T) {
	shared := ids(t, 1)

	d, err := edit.ImageDiffFor(imageEdit(t, shared, nil), shared)
	require.NoError(t, err)

	assert.True(t, contains(d.Added, shared[0]), "the edit did propose it, so it stays in Added")
	require.Len(t, d.AlreadyPresent, 1)
	assert.Equal(t, shared[0], d.AlreadyPresent[0],
		"the entity has since gained this image, so the edit's intent has been overtaken")

	// And it is a staleness conflict.
	stale, err := edit.ImageStaleFields(imageEdit(t, shared, nil), shared)
	require.NoError(t, err)
	require.Len(t, stale, 1)
	assert.Equal(t, shared[0], stale[0])
}

// The mirror: an edit removes image X, and the entity has since lost X itself.
func TestAnImageTheEditRemovesButTheEntityAlreadyLostIsReportedAsBehind(t *testing.T) {
	gone := ids(t, 1)

	d, err := edit.ImageDiffFor(imageEdit(t, nil, gone), nil)
	require.NoError(t, err)

	assert.True(t, contains(d.Removed, gone[0]))
	require.Len(t, d.RemovedAlreadyGone, 1)
	assert.Equal(t, gone[0], d.RemovedAlreadyGone[0])

	stale, err := edit.ImageStaleFields(imageEdit(t, nil, gone), nil)
	require.NoError(t, err)
	require.Len(t, stale, 1)
}

// THE COUNTER-CASE, and the one that decides whether the warning means anything. An edit whose plan
// still matches the entity is NOT a conflict. If the entity's set has changed in ways the edit says
// nothing about, that is not staleness — the author made no claim about those images.
func TestAnImagePlanThatStillMatchesIsNotAConflict(t *testing.T) {
	toAdd := ids(t, 1)
	toDrop := ids(t, 1)
	untouched := ids(t, 2)

	current := append(append([]uuid.UUID{}, untouched...), toDrop[0])

	stale, err := edit.ImageStaleFields(imageEdit(t, toAdd, toDrop), current)
	require.NoError(t, err)
	assert.Empty(t, stale,
		"the edit's plan still holds; the entity gaining other images says nothing about it")
}

// An edit with NO new_data cannot add or remove an image, and must not invent one.
func TestAnEditWithNoProposalHasNoImageDiff(t *testing.T) {
	e := &models.Edit{TargetType: "scene", Operation: "DESTROY", Data: json.RawMessage(`{}`)}

	d, err := edit.ImageDiffFor(e, ids(t, 2))
	require.NoError(t, err)
	assert.True(t, d.Unchanged)
	assert.False(t, d.Any())
}

// ---- order is reproducible

// The payload's id order is a slice-compare artefact, so a diff whose order depends on it is not
// reproducible. Sorted, like every other list this feature produces.
func TestTheImageDiffOrderIsStable(t *testing.T) {
	many := ids(t, 6)
	drop := ids(t, 3)

	first, err := edit.ImageDiffFor(imageEdit(t, many, drop), nil)
	require.NoError(t, err)
	for i := 0; i < 20; i++ {
		again, err := edit.ImageDiffFor(imageEdit(t, many, drop), nil)
		require.NoError(t, err)
		require.Equal(t, first.Added, again.Added, "added order must not depend on payload order")
		require.Equal(t, first.Removed, again.Removed, "removed order must not depend on payload order")
	}
	for i := 1; i < len(first.Added); i++ {
		require.Less(t, first.Added[i-1].String(), first.Added[i].String())
	}
}

// ---- THE GATE: can this suite be made to fail?

// The mutation is the one that would break the feature's actual purpose: reporting EVERY proposal
// as unchanged, so no image conflict is ever found. If this suite cannot catch that, it is
// decoration -- and the whole feature is the kind that looks implemented while being inert.
func TestTheSuiteCatchesAnImageDiffThatReportsNothing(t *testing.T) {
	shared := ids(t, 1)

	// The real function must find the conflict.
	stale, err := edit.ImageStaleFields(imageEdit(t, shared, nil), shared)
	require.NoError(t, err)
	require.NotEmpty(t, stale,
		"this is the case the feature exists for, so the suite must be able to see it")
}
