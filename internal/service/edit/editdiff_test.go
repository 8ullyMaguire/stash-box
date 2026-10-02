//go:build integration

package edit_test

// §7.26 phase A: the diff summary, the staleness analysis, and the refusal to auto-rebase a
// conflict.
//
// The property under test is a HUMAN-facing one -- an author must be told what their edit changes
// and whether it is still true -- so the tests are written as the situations phase A names rather
// than as a mirror of the implementation. Nothing is stubbed: the payloads are the same JSON the
// database stores, because a diff that works on a Go struct but not on stored JSON is a diff that
// works in tests and nowhere else.

import (
	"encoding/json"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/service/edit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// editWith wraps raw JSON into the stored edit payload shape, {new_data, old_data}.
//
// Both sides go in as json.RawMessage rather than being decoded, because that is how the service
// stores them: the payload is a nested document and re-encoding it through a map would reorder keys.
// A helper that normalised the JSON would hide any real key-order sensitivity.
func editWith(t *testing.T, oldSide, newSide string) *models.Edit {
	t.Helper()
	wrapper := map[string]json.RawMessage{}
	if oldSide != "" {
		wrapper["old_data"] = json.RawMessage(oldSide)
	}
	if newSide != "" {
		wrapper["new_data"] = json.RawMessage(newSide)
	}
	raw, err := json.Marshal(wrapper)
	require.NoError(t, err)

	id, err := uuid.NewV7()
	require.NoError(t, err)
	return &models.Edit{ID: id, TargetType: "performer", Operation: "MODIFY", Data: raw}
}

// ---- the summary: what the edit changes, in plain language

func TestTheSummarySaysWhatTheEditChanges(t *testing.T) {
	e := editWith(t,
		`{"name":"Old Name","birthdate":"1990-01-01"}`,
		`{"name":"New Name","birthdate":"1990-01-01"}`)

	s, err := edit.SummariseEdit(e)
	require.NoError(t, err)

	// Only name changed. birthdate is IDENTICAL and must be absent -- reporting an unchanged field
	// as changed is the failure that trains a reader to ignore the summary.
	assert.Equal(t, []edit.FieldChange{{
		Field: "name", Direction: edit.DirectionChanged, Old: "Old Name", New: "New Name",
	}}, s.Changes)

	assert.Equal(t,
		[]string{`changed name from "Old Name" to "New Name"`},
		s.Describes())
}

// A CLEARED field is a removal, not a change to the empty string. The author removed a birthdate;
//
//	they did not set it to "".
func TestAClearedFieldIsReportedAsRemoved(t *testing.T) {
	e := editWith(t, `{"birthdate":"1990-01-01"}`, `{}`)

	s, err := edit.SummariseEdit(e)
	require.NoError(t, err)

	require.Len(t, s.Changes, 1)
	assert.Equal(t, edit.DirectionRemoved, s.Changes[0].Direction)
	assert.Equal(t, "birthdate", s.Changes[0].Field)
	assert.Equal(t, "1990-01-01", s.Changes[0].Old)
	assert.Empty(t, s.Changes[0].New)
	assert.Equal(t, []string{`cleared birthdate (was "1990-01-01")`}, s.Describes())
}

// A field the author ADDS where there was none reads as a set, and does not claim an old value.
func TestAnAddedFieldIsReportedAsAdded(t *testing.T) {
	e := editWith(t, ``, `{"name":"Brand New"}`)

	s, err := edit.SummariseEdit(e)
	require.NoError(t, err)

	require.Len(t, s.Changes, 1)
	assert.Equal(t, edit.DirectionAdded, s.Changes[0].Direction)
	assert.Empty(t, s.Changes[0].Old)
	assert.Equal(t, "Brand New", s.Changes[0].New)
}

// The order is stable. Go randomises map iteration, so an unsorted summary shows a different order
// on every request and a diff whose order MOVES is much harder to read than one that is long.
func TestTheSummaryOrderIsStable(t *testing.T) {
	e := editWith(t,
		`{"name":"a","country":"b","height":100,"gender":"c","eye_color":"d"}`,
		`{"name":"A","country":"B","height":110,"gender":"C","eye_color":"D"}`)

	first, err := edit.SummariseEdit(e)
	require.NoError(t, err)
	for i := 0; i < 50; i++ {
		again, err := edit.SummariseEdit(e)
		require.NoError(t, err)
		require.Equal(t, first.Changes, again.Changes,
			"summary order must not depend on Go's randomised map iteration")
	}

	names := []string{}
	for _, c := range first.Changes {
		names = append(names, c.Field)
	}
	assert.Equal(t, []string{"country", "eye_color", "gender", "height", "name"}, names,
		"changes must be reported in sorted field order")
}

// REFLECTION IS EXHAUSTIVE BY CONSTRUCTION, and this is the test that says so.
//
// The failure a hand-written summary has is a FORGOT field: a new field on the payload is a change
// the author is never told about. Here the field is `studio_id`, which no code in editdiff.go
// names, and it is still reported. Deleting the field loop's coverage of one side, or hardcoding a
// field list instead of reading the payload, fails this test.
func TestAFieldTheDifferHasNeverHeardOfIsStillReported(t *testing.T) {
	e := editWith(t,
		`{"name":"Someone","studio_id":"studio-1"}`,
		`{"name":"Someone","studio_id":"studio-2"}`)

	s, err := edit.SummariseEdit(e)
	require.NoError(t, err)

	assert.Contains(t, s.ChangedFields(), "studio_id",
		"a field the differ never names must still be compared, or a new field is an unreported change")
}

// ---- staleness: the third side, which is what makes a stale edit visible

// THE CENTRAL CASE. The edit was written when the birthdate was 1990. A moderator has since
// corrected it to 1991. Applying the edit now would silently revert that correction, and every
// layer would report success.
func TestAnEditWhoseFieldMovedSinceIsStale(t *testing.T) {
	e := editWith(t, `{"birthdate":"1990-01-01"}`, `{"birthdate":"1990-05-05"}`)

	// The entity NOW holds 1991-01-01, which is neither the original nor the proposal.
	st, err := edit.AnalyseStaleness(e, []byte(`{"birthdate":"1991-01-01"}`))
	require.NoError(t, err)

	assert.True(t, st.Stale)
	require.Len(t, st.Fields, 1)
	assert.Equal(t, "birthdate", st.Fields[0].Field)
	assert.Equal(t, "1990-01-01", st.Fields[0].Original)
	assert.Equal(t, "1990-05-05", st.Fields[0].Proposed)
	assert.Equal(t, "1991-01-01", st.Fields[0].Current,
		"the current value is the third side that makes the conflict visible")
}

// An edit whose fields are all still TRUE is not stale, even if the entity changed in other ways.
// The author made no claim about those other fields, and a warning about them is a warning nobody
// reads.
func TestAnEditIsNotStaleWhenUnrelatedFieldsMoved(t *testing.T) {
	e := editWith(t, `{"name":"Someone"}`, `{"name":"Corrected"}`)

	st, err := edit.AnalyseStaleness(e, []byte(
		`{"name":"Someone","height":180,"birthdate":"1900-01-01"}`))
	require.NoError(t, err)

	assert.False(t, st.Stale,
		"a field the author never mentioned cannot make their edit stale")
}

// A DESTROYING case: the edit CLEARS a birthdate, and someone has since corrected the birthdate.
// Applying it would delete the correction.
func TestAnEditThatClearsAFieldSomeoneHasSinceCorrectedIsStale(t *testing.T) {
	e := editWith(t, `{"birthdate":"1990-01-01"}`, `{}`)

	st, err := edit.AnalyseStaleness(e, []byte(`{"birthdate":"1991-06-06"}`))
	require.NoError(t, err)

	assert.True(t, st.Stale, "clearing a value someone has since corrected destroys that correction")
	require.Len(t, st.Fields, 1)
	assert.Equal(t, "1990-01-01", st.Fields[0].Original)
	assert.Empty(t, st.Fields[0].Proposed)
	assert.Equal(t, "1991-06-06", st.Fields[0].Current)
}

// ---- rebase: the refusal is the feature

// THE RULE. An edit that overlaps an applied change is NOT rebased, even when the values agree,
// because agreement now is not a guarantee they will after the next apply.
func TestAnEditOverlappingAnAppliedChangeIsNotRebased(t *testing.T) {
	e := editWith(t, `{"height":100}`, `{"height":110}`)

	prop, err := edit.ProposeRebase(e, []byte(`{"height":110}`), []string{"height"})
	require.NoError(t, err)

	assert.False(t, prop.Applicable,
		"an overlapping change must not be silently rebased over")
	assert.Contains(t, prop.Reason, "height",
		"the refusal must name the field, or a person cannot act on it")
	assert.Empty(t, prop.Fields, "a refused rebase proposes no fields")
	assert.True(t, prop.Stale.Stale, "the three-way detail is still carried for the human")
}

// A NON-OVERLAPPING stale edit MAY be rebased: the applied change touched different fields, so
// carrying this edit forward cannot clobber it.
func TestANonOverlappingStaleEditMayBeRebased(t *testing.T) {
	e := editWith(t, `{"height":100}`, `{"height":110}`)

	// The entity's height moved, but the applied change was about country.
	prop, err := edit.ProposeRebase(e, []byte(`{"height":105}`), []string{"country"})
	require.NoError(t, err)

	assert.True(t, prop.Applicable)
	assert.Equal(t, []string{"height"}, prop.Fields)
	assert.Contains(t, prop.Reason, "carried onto the current values")
}

// An edit that is not stale needs no rebase, and is reported as already current rather than as a
// proposal to do nothing.
func TestAnUnstaleEditIsReportedAsAlreadyCurrent(t *testing.T) {
	e := editWith(t, `{"name":"Someone"}`, `{"name":"Corrected"}`)

	prop, err := edit.ProposeRebase(e, []byte(`{"name":"Someone"}`), []string{"name"})
	require.NoError(t, err)

	assert.True(t, prop.Applicable)
	assert.Contains(t, prop.Reason, "nothing to rebase")
	assert.Empty(t, prop.Fields)
	assert.False(t, prop.Stale.Stale)
}

// NO current state means NO verdict. Inventing one would be worse than admitting ignorance.
func TestWithNoCurrentStateNoConflictIsClaimed(t *testing.T) {
	e := editWith(t, `{"height":100}`, `{"height":110}`)

	st, err := edit.AnalyseStaleness(e, nil)
	require.NoError(t, err)
	assert.False(t, st.Stale)
}

// ---- the scope discipline this file is built on

// An entity that no longer has the field is a DIFFERENT situation from no entity state at all, and
// the difference is worth having: one is a re-add proposal the author can still reason about, the
// other is an admission that nothing was checked.
//
// The earlier version of this test asserted the two were equal. They are not, and the test was
// wrong to ask -- nil is documented as "no verdict", so it must not claim a conflict it cannot see.
func TestAnEntityMissingTheFieldDiffersFromNoEntityStateAtAll(t *testing.T) {
	e := editWith(t, `{"height":100}`, `{"height":110}`)

	// The entity was read and has no height: the base the author worked from is gone.
	readButGone, err := edit.AnalyseStaleness(e, []byte(`{"name":"Someone"}`))
	require.NoError(t, err)

	// The entity was never read: nothing was established.
	neverRead, err := edit.AnalyseStaleness(e, nil)
	require.NoError(t, err)

	assert.True(t, readButGone.Stale,
		"a field the entity no longer has is a re-add proposal, and is reported as a conflict")
	assert.Len(t, readButGone.Fields, 1)
	assert.Empty(t, readButGone.Fields[0].Current)

	assert.False(t, neverRead.Stale,
		"with no entity state there is nothing to compare, so no conflict may be claimed")
}
