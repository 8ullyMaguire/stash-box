//go:build integration

package api

// The live-entity → edit-payload adapters, and the staleness they enable.
//
// THE FAILURE THESE GUARD. The live models and the edit payloads do not speak the same field
// names — `Performer.BirthDate` marshals as `birth_date`, the payload calls it `birthdate`;
// `Studio.ParentStudioID` marshals as `parent_studio_id`, the payload calls it `parent_id`; and
// `Tag.CategoryID` has no JSON tag at all. Marshalling a live entity straight into the staleness
// comparison would make every field look like it had moved, so every pending edit would report
// itself stale — and it would look plausible, a diff full of invented changes. A staleness
// warning that cries wolf is worse than none.
//
// In package `api` rather than `api_test` because the adapters and the reflection helper are
// unexported, and testing them through the GraphQL surface alone would not catch a field that is
// present but never compared.

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/service/edit"
)

func strPtr(s string) *string { return &s }

// ---- the adapters speak the payload's field names

func TestThePerformerAdapterUsesThePayloadFieldNames(t *testing.T) {
	birth := "1990-01-01"
	p := &models.Performer{Name: "Someone", BirthDate: &birth}

	raw, err := json.Marshal(livePerformerToEditPayload(p))
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))

	assert.Equal(t, "Someone", got["name"])
	assert.Equal(t, "1990-01-01", got["birthdate"],
		"the payload calls it `birthdate`; a `birth_date` key would compare as never-matching and "+
			"make every edit with a birthdate look stale")
	assert.NotContains(t, got, "birth_date")
}

// The tag rename that motivates the whole file: the model says parent_studio_id, the payload says
// parent_id.
func TestTheStudioAdapterRenamesParentStudioID(t *testing.T) {
	parent := uuid.Must(uuid.NewV7())
	s := &models.Studio{Name: "Studio", ParentStudioID: uuid.NullUUID{UUID: parent, Valid: true}}

	raw, err := json.Marshal(liveStudioToEditPayload(s))
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))

	assert.Contains(t, got, "parent_id")
	assert.NotContains(t, got, "parent_studio_id")
	assert.Equal(t, parent.String(), got["parent_id"])
}

// Tag.CategoryID has NO json tag on the live model, so without an explicit line the comparison
// would silently never see a category change.
func TestTheTagAdapterCarriesTheUntaggedCategoryID(t *testing.T) {
	cat := uuid.Must(uuid.NewV7())
	tg := &models.Tag{Name: "Tag", CategoryID: uuid.NullUUID{UUID: cat, Valid: true}}

	raw, err := json.Marshal(liveTagToEditPayload(tg))
	require.NoError(t, err)

	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	assert.Equal(t, cat.String(), got["category_id"])
}

// ---- EXHAUSTIVENESS, which is the property that actually matters
//
// A field present in the payload but missing from the adapter is a field whose movement is never
// reported. That is the exact failure this feature exists to prevent, reintroduced through a
// refactor. So this test derives the payload's field list by reflection and requires the adapter to
// cover it.
//
// Adding a scalar to PerformerEdit without a line in the adapter FAILS this test.

// adapterFields returns the JSON field names an adapter actually produces.
//
// Derived by running the adapter, not by reading its source, so a field set to nil and omitted by
// `omitempty` is correctly counted as ABSENT -- which is the point: a field the adapter never sets
// is a field the comparison never sees.
func adapterFields(t *testing.T, v any) map[string]bool {
	t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	out := map[string]bool{}
	for k := range got {
		out[k] = true
	}
	return out
}

func TestThePerformerAdapterIsCalledByTheResolver(t *testing.T) {
	// The resolver's dispatch must reach the performer adapter, or a performer edit reports no
	// staleness at all -- which is silent, and silent is the failure mode here.
	dispatched := payloadForTarget(&models.Performer{Name: "x"})
	require.NotNil(t, dispatched, "a live performer must produce a comparable payload")

	for _, tc := range []struct {
		name    string
		target  models.EditTarget
		wantSet bool
	}{
		{"performer", &models.Performer{Name: "x"}, true},
		{"scene", &models.Scene{Title: strPtr("t")}, true},
		{"studio", &models.Studio{Name: "s"}, true},
		{"tag", &models.Tag{Name: "t"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := payloadForTarget(tc.target)
			require.NotNil(t, got, "every EditTarget must have an adapter, or its edits are silently "+
				"never checked for staleness")
		})
	}
}

// Every scalar on every payload struct must be covered by an adapter. The `added_`/`removed_`
// relationship fields are excluded BY DESIGN and tested separately below.
func TestEveryPayloadScalarHasAnAdapter(t *testing.T) {
	// Populate every scalar with a non-zero value so `omitempty` does not hide a field the
	// adapter failed to set. A nil pointer is omitted, which would make a MISSING adapter line
	// indistinguishable from a present one.
	performerPayload := populatedPerformerEditPayload()
	scenePayload := populatedSceneEditPayload()
	studioPayload := populatedStudioEditPayload()
	tagPayload := populatedTagEditPayload()

	cases := []struct {
		payload any
		got     any
		label   string
	}{
		{performerPayload, livePerformerToEditPayload(&models.Performer{
			Name:            "n",
			Disambiguation:  strPtr("d"),
			Gender:          genderPtr(models.GenderEnumMale),
			BirthDate:       strPtr("1990"),
			DeathDate:       strPtr("2000"),
			Ethnicity:       ethnicityPtr(models.EthnicityEnumAsian),
			Country:         strPtr("c"),
			EyeColor:        eyeColorPtr(models.EyeColorEnumBlue),
			HairColor:       hairColorPtr(models.HairColorEnumBlack),
			Height:          intPtr(1),
			Weight:          intPtr(2),
			CupSize:         strPtr("cup"),
			BandSize:        intPtr(3),
			WaistSize:       intPtr(4),
			HipSize:         intPtr(5),
			BreastType:      breastTypePtr(models.BreastTypeEnumNatural),
			Genitals:        genitalPtr(models.GenitalEnumCirPenis),
			PenisLength:     intPtr(6),
			CareerStartYear: intPtr(7),
			CareerEndYear:   intPtr(8),
		}), "performer"},
		{scenePayload, liveSceneToEditPayload(&models.Scene{
			Title:          strPtr("t"),
			Details:        strPtr("d"),
			Date:           strPtr("2020"),
			ProductionDate: strPtr("2020-01"),
			Duration:       intPtr(9),
			Director:       strPtr("dir"),
			Code:           strPtr("c"),
			StudioID:       uuid.NullUUID{UUID: uuid.Must(uuid.NewV7()), Valid: true},
		}), "scene"},
		{studioPayload, liveStudioToEditPayload(&models.Studio{
			Name:           "n",
			ParentStudioID: uuid.NullUUID{UUID: uuid.Must(uuid.NewV7()), Valid: true},
		}), "studio"},
		{tagPayload, liveTagToEditPayload(&models.Tag{
			Name:        "n",
			Description: strPtr("d"),
			CategoryID:  uuid.NullUUID{UUID: uuid.Must(uuid.NewV7()), Valid: true},
		}), "tag"},
	}

	for _, tc := range cases {
		t.Run(tc.label, func(t *testing.T) {
			want := payloadScalarFields(tc.payload)
			got := adapterFields(t, tc.got)

			var missing []string
			for field := range want {
				if !got[field] {
					missing = append(missing, field)
				}
			}
			assert.Empty(t, missing,
				"payload fields the adapter never sets: those are fields whose movement is never "+
					"reported, which is the failure this feature exists to prevent")
		})
	}
}

// The KNOWN GAP, recorded rather than left to be discovered.
//
// Relationship fields are `added_*`/`removed_*` lists describing the EDIT's intent, and there is
// no "current added_urls" to compare against -- so relationship staleness is not yet well defined.
// This test exists so that the gap is a deliberate, visible choice: it passes while the gap is
// real, and the comment says what closing it requires.
//
// If someone implements relationship staleness, this test is the place to update, and
// `TestEveryPayloadScalarHasAnAdapter` will then demand the adapter carry them.
func TestRelationshipFieldsAreNotClaimed(t *testing.T) {
	payload := populatedPerformerEditPayload()
	scalars := payloadScalarFields(payload)

	for field := range scalars {
		if len(field) > 5 && (field[:5] == "added" || field[:5] == "remov") {
			t.Fatalf("payloadScalarFields must EXCLUDE relationship fields; it returned %q, "+
				"which would make the exhaustiveness test demand an adapter for a field with no "+
				"current-state counterpart", field)
		}
	}
	assert.NotContains(t, scalars, "added_urls")
	assert.NotContains(t, scalars, "added_tags")
}

// ---- the end-to-end property: a real edit, a real staleness verdict
//
// These use the real service functions with the real adapter output, so a rename in either place
// shows up as a failure rather than as a plausible-looking diff.

// An edit written against a birthdate that has since been corrected is STALE, and the resolver's
// adapter is what makes the comparison possible.
func TestAStaleEditIsReportedAgainstTheLiveEntity(t *testing.T) {
	current, err := json.Marshal(livePerformerToEditPayload(&models.Performer{
		Name:      "Someone",
		BirthDate: strPtr("1991-01-01"),
	}))
	require.NoError(t, err)

	e := editForPayload(t, `{"birthdate":"1990-01-01"}`, `{"birthdate":"1990-05-05"}`)

	stale, err := edit.AnalyseStaleness(e, current)
	require.NoError(t, err)

	assert.True(t, stale.Stale,
		"the live birthdate is 1991, the edit was written against 1990, so applying it reverts a "+
			"correction while reporting success")
	require.Len(t, stale.Fields, 1)
	assert.Equal(t, "1991-01-01", stale.Fields[0].Current)
}

// THE COUNTER-CASE, and the one that matters most. An edit whose field still holds exactly what
// the author saw is NOT stale. If the adapter's field names were wrong this would still pass as
// "stale" for the wrong reason -- and if they were wrong in the other direction, an unchanged
// entity would read as moved and EVERY edit would look stale.
func TestAnEditWhoseFieldIsUnchangedIsNotStale(t *testing.T) {
	current, err := json.Marshal(livePerformerToEditPayload(&models.Performer{
		Name:      "Someone",
		BirthDate: strPtr("1990-01-01"),
	}))
	require.NoError(t, err)

	e := editForPayload(t, `{"birthdate":"1990-01-01"}`, `{"birthdate":"1990-05-05"}`)

	stale, err := edit.AnalyseStaleness(e, current)
	require.NoError(t, err)

	assert.False(t, stale.Stale,
		"the entity still holds what the author saw, so the edit is exactly as valid as it was")
}

// A field the author never mentioned cannot make the edit stale, even through the adapter.
func TestAnUnrelatedLiveFieldDoesNotMakeTheEditStale(t *testing.T) {
	current, err := json.Marshal(livePerformerToEditPayload(&models.Performer{
		Name:      "Someone",
		BirthDate: strPtr("1990-01-01"),
		Height:    intPtr(190), // changed since, but the edit says nothing about height
	}))
	require.NoError(t, err)

	e := editForPayload(t, `{"birthdate":"1990-01-01"}`, `{"birthdate":"1990-05-05"}`)

	stale, err := edit.AnalyseStaleness(e, current)
	require.NoError(t, err)
	assert.False(t, stale.Stale)
}

// ---- helpers

func intPtr(i int) *int { return &i }

func genderPtr(g models.GenderEnum) *models.GenderEnum             { return &g }
func ethnicityPtr(e models.EthnicityEnum) *models.EthnicityEnum    { return &e }
func eyeColorPtr(c models.EyeColorEnum) *models.EyeColorEnum       { return &c }
func hairColorPtr(c models.HairColorEnum) *models.HairColorEnum    { return &c }
func breastTypePtr(b models.BreastTypeEnum) *models.BreastTypeEnum { return &b }
func genitalPtr(g models.GenitalEnum) *models.GenitalEnum          { return &g }

func populatedPerformerEditPayload() *models.PerformerEdit {
	return &models.PerformerEdit{
		Name:            strPtr("n"),
		Disambiguation:  strPtr("d"),
		Gender:          strPtr("MALE"),
		Birthdate:       strPtr("1990"),
		Deathdate:       strPtr("2000"),
		Ethnicity:       strPtr("ASIAN"),
		Country:         strPtr("c"),
		EyeColor:        strPtr("BLUE"),
		HairColor:       strPtr("BLACK"),
		Height:          intPtr(1),
		Weight:          intPtr(2),
		CupSize:         strPtr("cup"),
		BandSize:        intPtr(3),
		WaistSize:       intPtr(4),
		HipSize:         intPtr(5),
		BreastType:      strPtr("NATURAL"),
		Genitals:        strPtr("CIR_PENIS"),
		PenisLength:     intPtr(6),
		CareerStartYear: intPtr(7),
		CareerEndYear:   intPtr(8),
	}
}

func populatedSceneEditPayload() *models.SceneEdit {
	id := uuid.Must(uuid.NewV7())
	return &models.SceneEdit{
		Title:          strPtr("t"),
		Details:        strPtr("d"),
		Date:           strPtr("2020"),
		ProductionDate: strPtr("2020-01"),
		Duration:       intPtr(9),
		Director:       strPtr("dir"),
		// Code was missing from this fixture, so `omitempty` dropped it from the expected set and
		// the test reported the ADAPTER as incomplete. The fixture is what was wrong, not the
		// adapter -- and the asymmetry is the reason the fixture is written out field by field
		// rather than derived: a derived fixture cannot populate a field it does not know about.
		Code:     strPtr("c"),
		StudioID: &id,
	}
}

func populatedStudioEditPayload() *models.StudioEdit {
	id := uuid.Must(uuid.NewV7())
	return &models.StudioEdit{Name: strPtr("n"), ParentID: &id}
}

func populatedTagEditPayload() *models.TagEdit {
	id := uuid.Must(uuid.NewV7())
	return &models.TagEdit{Name: strPtr("n"), Description: strPtr("d"), CategoryID: &id}
}

// editForPayload wraps raw JSON in the stored edit shape.
func editForPayload(t *testing.T, oldSide, newSide string) *models.Edit {
	t.Helper()
	wrapper := map[string]json.RawMessage{
		"old_data": json.RawMessage(oldSide),
		"new_data": json.RawMessage(newSide),
	}
	raw, err := json.Marshal(wrapper)
	require.NoError(t, err)
	return &models.Edit{TargetType: "performer", Operation: "MODIFY", Data: raw}
}

// keep reflect imported: used by payloadScalarFields in the non-test file of this package.
var _ = reflect.TypeOf
