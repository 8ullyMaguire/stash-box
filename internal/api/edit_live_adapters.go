package api

// Live-entity → edit-payload adapters, for the staleness comparison (SPEC §7.26 phase A).
//
// WHY THIS FILE EXISTS, EXPLICITLY. The diff summary and staleness analysis work in the field
// names of the stored edit payload — `birthdate`, `parent_id`, `name`. The live models do NOT
// speak those names: `Performer.BirthDate` marshals as `birth_date`, `Studio.ParentStudioID` as
// `parent_studio_id`, and `Tag.CategoryID` has no JSON tag at all, so it marshals as
// `CategoryID`.
//
// Marshalling a live entity and handing it to the comparison would therefore make EVERY field look
// like it had moved, and every pending edit would report itself stale. Worse, it would look
// plausible: a diff full of "changed birthdate from 1990 to 1991" when the real birthdate never
// changed. A staleness warning that cries wolf is worse than none, because people stop reading it.
//
// So the mapping is written out, per type, and it is the SAME mapping the diff side uses in
// `extension_edit_details.go` — `ed.nullUUID(orig.ParentStudioID, e.ParentID)` there, the
// corresponding field here. That is deliberate duplication and worth stating: the two directions
// must agree on field names, and a single shared function cannot enforce that because one takes an
// input struct and the other takes a live model.
//
// EVERY SCALAR IS COVERED. A missed field is not a cosmetic gap — it is a field whose movement
// goes unreported, which is the failure this whole feature exists to prevent. So this file lists
// each field of each payload struct explicitly, and `TestEveryPayloadScalarHasAnAdapter` fails if a
// field is added to a payload struct without a line here.
//
// RELATIONSHIP FIELDS ARE DELIBERATELY ABSENT. The payload structs express relationships as
// `added_*` / `removed_*` lists (added_urls, removed_tags, added_performers), which are about the
// EDIT's intent, not about the entity's current value. There is no "current added_urls" to
// compare against, so a staleness check on them is not merely hard — it is not yet well defined.
// Rather than invent a definition and ship a comparison that looks authoritative, relationship
// staleness is left out, and `TestRelationshipFieldsAreNotClaimed` records that as a known gap
// rather than leaving it to be discovered. The scalar fields are where an author's factual claims
// live, and those are covered today.

import (
	"reflect"
	"strings"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/models"
)

// livePerformerToEditPayload renders a live performer in the edit payload's field names.
//
// The enum pointers are read as strings rather than converted: the payload stores the raw enum
// string, and comparing `"MALE"` to a marshalled enum's string form is what the stored `old_data`
// already contains, so a string is the comparable form.
func livePerformerToEditPayload(p *models.Performer) *models.PerformerEdit {
	if p == nil {
		return nil
	}
	out := &models.PerformerEdit{
		Name:            stringPtr(p.Name),
		Disambiguation:  p.Disambiguation,
		Gender:          enumString(p.Gender),
		Birthdate:       p.BirthDate,
		Deathdate:       p.DeathDate,
		Ethnicity:       enumString(p.Ethnicity),
		Country:         p.Country,
		EyeColor:        enumString(p.EyeColor),
		HairColor:       enumString(p.HairColor),
		Height:          p.Height,
		Weight:          p.Weight,
		CupSize:         p.CupSize,
		BandSize:        p.BandSize,
		WaistSize:       p.WaistSize,
		HipSize:         p.HipSize,
		BreastType:      enumString(p.BreastType),
		Genitals:        enumString(p.Genitals),
		PenisLength:     p.PenisLength,
		CareerStartYear: p.CareerStartYear,
		CareerEndYear:   p.CareerEndYear,
	}
	// The URL and image fields are relationship-shaped and deliberately not carried; see the file
	// comment. `urls` in the payload is AddedUrls/RemovedUrls, which have no current-state
	// counterpart.
	return out
}

func liveSceneToEditPayload(s *models.Scene) *models.SceneEdit {
	if s == nil {
		return nil
	}
	return &models.SceneEdit{
		Title:          s.Title,
		Details:        s.Details,
		Date:           s.Date,
		ProductionDate: s.ProductionDate,
		Duration:       s.Duration,
		Director:       s.Director,
		// Found by TestEveryPayloadScalarHasAnAdapter, which failed with "the adapter never sets:
		// [code]" -- a genuine gap, not a false positive. Scene.Code exists on both the live model
		// and the payload under the same name, so the fix is one line and the omission had been
		// invisible: a scene edit that changed `code` would never have been reported as stale.
		Code:     s.Code,
		StudioID: nullUUIDToPtr(s.StudioID),
		// ProposedStudio / ProposedTags / ProposedPerformers (#25) are deliberately absent: they are
		// edit-only instructions with no live counterpart, which is why `isEntityStateField` excludes
		// them by name rather than this adapter carrying a zero value for each.
	}
}

func liveStudioToEditPayload(s *models.Studio) *models.StudioEdit {
	if s == nil {
		return nil
	}
	return &models.StudioEdit{
		// `parent_id` in the payload, `parent_studio_id` in the model. The rename is the reason
		// this file exists at all.
		Name:     stringPtr(s.Name),
		ParentID: nullUUIDToPtr(s.ParentStudioID),
	}
}

func liveTagToEditPayload(t *models.Tag) *models.TagEdit {
	if t == nil {
		return nil
	}
	return &models.TagEdit{
		Name:        stringPtr(t.Name),
		Description: t.Description,
		// `CategoryID` carries no JSON tag on the live model, so the tag name is not the field
		// name the payload uses. Without this line the comparison would silently never see a
		// category change.
		CategoryID: nullUUIDToPtr(t.CategoryID),
	}
}

// stringPtr takes a address of a live model's non-pointer string, which the payload declares as
// *string.
func stringPtr(s string) *string { return &s }

// enumString renders a nullable enum as the string form the edit payload stores.
//
// The payload's fields are *string because the edit records whatever the client sent, not a
// resolved enum. Comparing that against a marshalled enum would compare `"MALE"` to `"MALE"` only
// by luck of how the enum marshals, so it is converted here explicitly.
func enumString[T ~string](e *T) *string {
	if e == nil {
		return nil
	}
	v := string(*e)
	return &v
}

// nullUUIDToPtr converts a nullable UUID to the plain pointer the payload declares.
func nullUUIDToPtr(u uuid.NullUUID) *uuid.UUID {
	if !u.Valid {
		return nil
	}
	v := u.UUID
	return &v
}

// payloadScalarFields lists the JSON field names of every scalar on each payload struct.
//
// Used by the test that keeps this file exhaustive. Computed by reflection so a field added to a
// payload struct shows up as a MISSING adapter rather than as a silently uncompared field.
func payloadScalarFields(v any) map[string]bool {
	out := map[string]bool{}
	rt := reflect.TypeOf(v)
	if rt == nil {
		return out
	}
	// The payload structs are passed as POINTERS (that is how the adapters take them), and
	// NumField panics on a pointer. A helper that panics on its own input is a helper that gets
	// called with the wrong thing eventually, so deref rather than assume.
	for rt.Kind() == reflect.Ptr {
		rt = rt.Elem()
	}
	if rt.Kind() != reflect.Struct {
		return out
	}
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		tag := f.Tag.Get("json")
		if tag == "" || tag == "-" {
			continue
		}
		name := tag
		for j := 0; j < len(tag); j++ {
			if tag[j] == ',' {
				name = tag[:j]
				break
			}
		}
		if !isEntityStateField(name) {
			continue
		}
		out[name] = true
	}
	return out
}

// isEntityStateField reports whether a payload field is a claim about the entity's CURRENT state.
//
// TWO categories are excluded, and both because there is no live value to compare against --
// comparing against a missing value would report a conflict that does not exist:
//
//   - `added_*` / `removed_*`: the EDIT's intent, expressed as a diff. There is no "current
//     added_urls"; the entity simply has urls. Relationship staleness is not yet well defined,
//     and inventing a definition would ship a comparison that looks authoritative.
//
//   - `draft_id`: which DRAFT an edit grew from. `SceneEdit.DraftID` and `TagEdit.DraftID` carry
//     it; no live Scene or Tag model has a draft id at all (measured: zero hits across
//     model_scene.go, model_tag.go, model_performer.go). It is provenance about the edit, not a
//     property of the entity.
//
//   - #25's proposals (`proposed_studio`, `proposed_tags`, `proposed_performers`): an edit-only
//     instruction to CREATE a studio/tag/performer that does not exist yet, consumed and cleared
//     when the edit is applied. There is no live counterpart to compare it against, and the reason is
//     structural rather than incidental: a studio either exists or does not, and `studio_id` is the
//     live value for that question. "A studio somebody meant to create" is not a second state of a
//     scene, so a staleness comparison for it would have nothing to compare.
//
// The exhaustiveness test demands an adapter for everything NOT excluded here, so adding a
// genuinely comparable field to a payload struct fails the test until an adapter line exists --
// which is the point. Adding a name to this list is a claim that it is not entity state, and the
// reason belongs in the comment above.
func isEntityStateField(name string) bool {
	switch {
	case strings.HasPrefix(name, "added"), strings.HasPrefix(name, "remov"):
		return false
	case name == "draft_id",
		name == "proposed_studio",
		name == "proposed_tags",
		name == "proposed_performers":
		return false
	}
	return true
}
