package edit

// The image before/after diff (SPEC §7.26 phase A, item "Image before/after diff").
//
// WHAT THE PLAN ASKED FOR, AND WHAT THE DATA ACTUALLY SUPPORTS. The plan says to read "the
// existing image history". There is no image history of replacements: `images` has no versioning
// column, and `image_audit` records only `CATEGORIZE` / `ORGANIZE` — an image's categorisation
// trail, which is a different thing entirely (measured: the action CHECK constraint admits no
// third value, and the only writer is `internal/service/image/service.go:618`).
//
// So "image history" as a replacement log does not exist, and inventing one would need a migration
// to start recording from today, leaving every existing edit with no history at all. That is a
// worse answer than the one below.
//
// WHAT EXISTS INSTEAD, and it is enough. An image edit is stored as `added_images` and
// `removed_images`, computed at write time by `utils.SliceCompare(newIds, existingIds)`. That pair
// does NOT reconstruct the author's original set: an image removed and re-added is
// indistinguishable from one never removed, so any claim to recover "what they saw" would be
// fiction.
//
// It does answer the question a reviewer actually asks — which images does this edit add, which
// does it remove, and does that plan still match the entity? Given the proposal A/R and today's
// membership C:
//
//   A ∩ C  the entity has since gained it anyway; the intent is overtaken
//   A ∖ C  genuinely new
//   R ∩ C  genuinely removable
//   R ∖ C  already gone; the edit is behind
//
// THAT is the three-way idea applied to image membership rather than to scalars, and it is
// invisible to the scalar staleness pass, which skips `added_*` / `removed_*` by design
// (`isEntityStateField` in internal/api). So without this file an image-only edit can never be
// reported as stale.
//
// WHAT IS DELIBERATELY NOT CLAIMED. There is no before/after IMAGE here — no pixels, no previous
// version of a swapped file. What this gives is the membership diff: which image ids enter, which
// leave, and whether that plan still matches the entity. Calling it a "before/after" view without
// saying so would overstate it, so the type is named `ImageDiff` and the fields say "added",
// "removed", "already present".

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/models"
)

// ImageDiff is the membership diff for one edit's image change.
type ImageDiff struct {
	// Added are the images this edit proposes to attach.
	Added []uuid.UUID
	// Removed are the images this edit proposes to detach.
	Removed []uuid.UUID
	// AlreadyPresent are images the edit adds that the entity has since gained anyway.
	//
	// This is the interesting set, and it is why a naive "added" list is not enough: an edit
	// proposing image X, applied to an entity that already has X, is not an addition -- it is a
	// no-op that would nonetheless show as a change. Reporting it separately is what lets a
	// reviewer see that the edit's intent has been overtaken.
	AlreadyPresent []uuid.UUID
	// RemovedAlreadyGone are images the edit removes that the entity no longer has.
	RemovedAlreadyGone []uuid.UUID
	// Unchanged is true when the edit proposes no membership change at all.
	Unchanged bool
}

// Describes renders the diff as sentences a person can read.
func (d ImageDiff) Describes() []string {
	var out []string
	for _, id := range d.Added {
		out = append(out, fmt.Sprintf("adds image %s", id))
	}
	for _, id := range d.Removed {
		out = append(out, fmt.Sprintf("removes image %s", id))
	}
	for _, id := range d.AlreadyPresent {
		out = append(out, fmt.Sprintf("adds image %s, which the entity has since gained anyway", id))
	}
	for _, id := range d.RemovedAlreadyGone {
		out = append(out, fmt.Sprintf("removes image %s, which the entity no longer has", id))
	}
	if len(out) == 0 {
		return []string{"changes no images"}
	}
	return out
}

// Any reports whether the edit touches images at all.
//
// Used to keep the image diff out of the way on the ~most edits that carry no image change, since
// an empty diff block on every edit is noise.
func (d ImageDiff) Any() bool {
	return len(d.Added) > 0 || len(d.Removed) > 0
}

// ImageDiffFor computes the image membership diff for an edit against the entity's CURRENT set.
//
// currentImages is the entity's present membership. It is passed in rather than fetched, for the
// same reason the staleness analysis takes current JSON: this stays a pure function of its inputs,
// so it is testable without a database and cannot become a second opinion about what an edit means.
//
// The three-way reading: the edit proposes A (add) and R (remove). Against today's set C:
//
//   - A ∩ C  -> already present, the intent has been overtaken
//   - A ∖ C  -> genuinely new
//   - R ∩ C  -> genuinely removable
//   - R ∖ C  -> already gone, the edit is behind
//
// A set is reported in EVERY bucket that applies, not just the first match. An image in both A and C
// is `already present` AND in `added` — because the edit did propose it, and hiding that would make
// the diff disagree with the payload.
func ImageDiffFor(edit *models.Edit, currentImages []uuid.UUID) (ImageDiff, error) {
	if edit == nil {
		return ImageDiff{}, fmt.Errorf("edit: a nil edit has no image diff")
	}

	added, removed, err := imageFields(edit)
	if err != nil {
		return ImageDiff{}, err
	}

	current := make(map[uuid.UUID]bool, len(currentImages))
	for _, id := range currentImages {
		current[id] = true
	}

	out := ImageDiff{}
	for _, id := range added {
		out.Added = append(out.Added, id)
		if current[id] {
			out.AlreadyPresent = append(out.AlreadyPresent, id)
		}
	}
	for _, id := range removed {
		out.Removed = append(out.Removed, id)
		if !current[id] {
			out.RemovedAlreadyGone = append(out.RemovedAlreadyGone, id)
		}
	}

	// Sorted, because the payload's list order is a slice-compare artefact and a diff whose order
	// depends on that is not reproducible.
	sortUUIDs(out.Added)
	sortUUIDs(out.Removed)
	sortUUIDs(out.AlreadyPresent)
	sortUUIDs(out.RemovedAlreadyGone)
	out.Unchanged = !out.Any()
	return out, nil
}

// ImageStaleFields returns the image ids whose plan no longer matches the entity.
//
// Named for the field it would appear under rather than reusing `Staleness`, because an image id
// is not a field name and reporting it as one would be a lie about the shape of the data. The
// caller decides how to present it.
func ImageStaleFields(edit *models.Edit, currentImages []uuid.UUID) ([]uuid.UUID, error) {
	d, err := ImageDiffFor(edit, currentImages)
	if err != nil {
		return nil, err
	}

	// An image the edit adds and the entity already has is a conflict; an image the edit removes
	// and the entity has already lost is a conflict. Both mean the author was looking at a
	// different set than the one in front of them.
	seen := map[uuid.UUID]bool{}
	var out []uuid.UUID
	for _, id := range d.AlreadyPresent {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	for _, id := range d.RemovedAlreadyGone {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	sortUUIDs(out)
	return out, nil
}

// ---------------------------------------------------------------- helpers

// imageFields reads the added/removed image ids out of an edit's stored payload.
//
// Read from the STORED payload rather than recomputed from the entity, for the same reason the
// scalar summary is: the payload is what the votes were cast on, and recomputing would be a second
// implementation that can disagree with the first.
func imageFields(edit *models.Edit) (added, removed []uuid.UUID, err error) {
	var wrapper map[string]json.RawMessage
	if err := json.Unmarshal(edit.Data, &wrapper); err != nil {
		return nil, nil, fmt.Errorf("edit: parsing the edit payload: %w", err)
	}
	raw, ok := wrapper["new_data"]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		// No proposal: an edit with no new_data cannot add or remove an image.
		return nil, nil, nil
	}
	var payload struct {
		AddedImages   []uuid.UUID `json:"added_images"`
		RemovedImages []uuid.UUID `json:"removed_images"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, nil, fmt.Errorf("edit: parsing the image fields: %w", err)
	}
	return payload.AddedImages, payload.RemovedImages, nil
}

// sortUUIDs orders ids deterministically.
//
// By the STRING form, not by a v7 timestamp: this repo's `uuid.UUID` is a plain 16-byte array with
// no Time field, and a v7-aware sort would be both impossible here and wrong to assume elsewhere.
// String order over the canonical form is stable and total, which is all a diff needs.
func sortUUIDs(ids []uuid.UUID) {
	sort.Slice(ids, func(i, j int) bool {
		return ids[i].String() < ids[j].String()
	})
}
