package edit

// Plain-language diff summary and staleness analysis for a pending edit (SPEC §7.26 phase A,
// items #11, #40, #41, #94).
//
// THE FAILURE THIS PREVENTS. A pending edit records what the entity looked like when the edit was
// written (`old_data`) and what the author proposed (`new_data`). If the entity has changed since,
// the edit is STALE — and it is stale in the worst way: correct about a value that has since moved.
// An author who wrote "this performer was born 1990" and whose edit is applied after a moderator
// corrected it to 1991 has silently reverted a correction, and every layer reports success.
//
// Nothing in the tree detects this today. `validateEditPrerequisites` checks only that the vote is
// still PENDING, and `reflect.DeepEqual(old, new)` in each processor is a no-op check on the
// author's own payload, not a comparison against the entity.
//
// WHAT IS BUILT HERE, and the order matters:
//
//   - FieldSummary: which fields changed and in which DIRECTION, read from the edit's existing
//     old/new payloads rather than recomputed by replaying the edit.
//
//   - Staleness: which of those fields the entity has since moved underneath. This is the
//     three-way comparison — original, proposed, current — and it is what distinguishes "still
//     applicable" from "confidently wrong".
//
//   - Rebase: a PROPOSAL, never an application. §7.26 phase A is explicit that an auto-rebase that
//     silently resolves a conflict is worse than no auto-rebase, so a rebase is only offered when
//     the rebased edit's fields do NOT overlap the applied change, and anything overlapping falls
//     back to the three-way view for a human.
//
// WHY REFLECTION rather than four hand-written summaries. There are four target types
// (performer, scene, studio, tag) with overlapping but different field sets, and a hand-written
// summary per type is four places to forget a field — and a forgotten field is a change the author
// is never told about, which is the whole failure this file exists to fix. The JSON tags are
// already the field names the API speaks, so reading them is both exhaustive and correct by
// construction: a new field with a JSON tag is covered the moment it is added.
//
// The cost is stated rather than hidden: reflection cannot see a field added without a tag, and it
// compares what is SERIALISED rather than the domain. Both are acceptable here because the summary
// is for a human reading a diff, not an input to the apply path. The apply path keeps its own
// explicit, typed checks — this must never become load-bearing for correctness.

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/stashapp/stash-box/internal/models"
)

// ChangeDirection says which way a field moved.
type ChangeDirection string

const (
	// DirectionAdded means the edit introduces a value where there was none.
	DirectionAdded ChangeDirection = "added"
	// DirectionRemoved means the edit clears a value that was set.
	DirectionRemoved ChangeDirection = "removed"
	// DirectionChanged means the edit replaces one value with a different one.
	DirectionChanged ChangeDirection = "changed"
)

// FieldChange is one field's movement between the edit's original and proposed values.
type FieldChange struct {
	// Field is the JSON field name, which is what the API and the client both speak.
	Field string
	// Direction is which way it moved.
	Direction ChangeDirection
	// Old is the value the edit was written against, rendered for display.
	Old string
	// New is the value the edit proposes, rendered for display.
	New string
}

// FieldSummary is the plain-language account of what an edit changes.
type FieldSummary struct {
	Changes []FieldChange
}

// Describes renders the summary as one sentence per change, in a stable order.
//
// Stable, and deliberately so: Go randomises map iteration, so an unsorted rendering shows a
// different order on every request, and a diff whose order moves is much harder to read than one
// that is merely long.
func (s FieldSummary) Describes() []string {
	out := make([]string, 0, len(s.Changes))
	for _, c := range s.Changes {
		switch c.Direction {
		case DirectionAdded:
			out = append(out, fmt.Sprintf("set %s to %q (was empty)", c.Field, c.New))
		case DirectionRemoved:
			out = append(out, fmt.Sprintf("cleared %s (was %q)", c.Field, c.Old))
		default:
			out = append(out, fmt.Sprintf("changed %s from %q to %q", c.Field, c.Old, c.New))
		}
	}
	return out
}

// ChangedFields returns just the field names, sorted.
//
// Separate from the changes because the OVERLAP question is about names: rebase needs to know
// whether this edit and an applied change touched the same field, and comparing rendered strings
// would make that a question about display formatting.
func (s FieldSummary) ChangedFields() []string {
	out := make([]string, 0, len(s.Changes))
	for _, c := range s.Changes {
		out = append(out, c.Field)
	}
	sort.Strings(out)
	return out
}

// SummariseEdit compares an edit's own old and new payloads.
//
// It reads what the edit RECORDED rather than recomputing anything, which is what §7.26 asks for
// ("read from the existing edit diff, not recomputed"). Recomputing would mean replaying the
// author's input against the database, and that is a second implementation of the edit that can
// disagree with the first.
//
// A nil or empty old payload means every populated new field is DirectionAdded, which is the
// honest reading of a CREATE and not a special case.
func SummariseEdit(edit *models.Edit) (FieldSummary, error) {
	if edit == nil {
		return FieldSummary{}, fmt.Errorf("edit: a nil edit has no summary")
	}

	oldFields, err := payloadFields(edit, "old_data")
	if err != nil {
		return FieldSummary{}, err
	}
	newFields, err := payloadFields(edit, "new_data")
	if err != nil {
		return FieldSummary{}, err
	}

	// The union, so a field present on only one side is still compared. Iterating only the new
	// side would miss a REMOVAL, which is exactly the change an author most needs told about.
	names := make([]string, 0, len(oldFields)+len(newFields))
	seen := make(map[string]bool, len(oldFields)+len(newFields))
	for k := range oldFields {
		if !seen[k] {
			seen[k] = true
			names = append(names, k)
		}
	}
	for k := range newFields {
		if !seen[k] {
			seen[k] = true
			names = append(names, k)
		}
	}
	sort.Strings(names)

	var out FieldSummary
	for _, name := range names {
		oldRaw, inOld := oldFields[name]
		newRaw, inNew := newFields[name]

		switch {
		case !inOld && !inNew:
			continue
		case !inOld:
			// Present only in the proposal: an addition.
			if isEmptyValue(newRaw) {
				continue
			}
			out.Changes = append(out.Changes, FieldChange{
				Field: name, Direction: DirectionAdded, Old: "", New: renderValue(newRaw),
			})
		case !inNew:
			// Present only in the original: a removal.
			if isEmptyValue(oldRaw) {
				continue
			}
			out.Changes = append(out.Changes, FieldChange{
				Field: name, Direction: DirectionRemoved, Old: renderValue(oldRaw), New: "",
			})
		default:
			if jsonEqual(oldRaw, newRaw) {
				continue
			}
			// A field that goes from a value to nothing is a REMOVAL, not a change to "". The
			// distinction matters for the direction a reader is shown, and `omitempty` means an
			// absent field is how this codebase spells "cleared".
			if isEmptyValue(newRaw) {
				out.Changes = append(out.Changes, FieldChange{
					Field: name, Direction: DirectionRemoved, Old: renderValue(oldRaw), New: "",
				})
				continue
			}
			if isEmptyValue(oldRaw) {
				out.Changes = append(out.Changes, FieldChange{
					Field: name, Direction: DirectionAdded, Old: "", New: renderValue(newRaw),
				})
				continue
			}
			out.Changes = append(out.Changes, FieldChange{
				Field: name, Direction: DirectionChanged,
				Old: renderValue(oldRaw), New: renderValue(newRaw),
			})
		}
	}

	return out, nil
}

// StaleField records a field whose value moved AFTER the edit was written.
type StaleField struct {
	// Field is the JSON field name.
	Field string
	// Original is what the edit was written against.
	Original string
	// Proposed is what the edit wants.
	Proposed string
	// Current is what the entity holds now. This is the third side, and the one that makes the
	// failure visible: the author and the moderator can both be right about their own values and
	// still be applying an edit about a value that no longer exists.
	Current string
}

// Staleness is the three-way analysis: which of an edit's fields the entity has moved under.
type Staleness struct {
	// Stale is true when at least one field has moved.
	Stale bool
	// Fields are the specific conflicts, sorted.
	Fields []StaleField
}

// Overlaps returns whether this edit and an applied change touched a COMMON field.
//
// Common, not equal: two edits that both set `height` conflict even with different values, because
// whichever applies second silently wins over the other's intent. This is what decides whether a
// rebase may be offered at all.
func (s Staleness) Overlaps(appliedFields []string) bool {
	other := make(map[string]bool, len(appliedFields))
	for _, f := range appliedFields {
		other[f] = true
	}
	for _, f := range s.Fields {
		if other[f.Field] {
			return true
		}
	}
	return false
}

// AnalyseStaleness compares an edit's recorded values against the entity's CURRENT values.
//
// The entity is supplied as its JSON representation rather than fetched here, so this function is a
// pure comparison with no database and no service wiring — which is what makes it testable at all,
// and what stops a staleness check from becoming a second code path with its own opinions.
//
// A field that the edit does not touch is NOT stale, even if the entity changed it: the author made
// no claim about it. That distinction is the point of comparing the FIELD SETS first — a naive
// "compare the whole entity" would mark every pending edit stale the moment anything about the
// entity moved, which is a warning nobody would read.
func AnalyseStaleness(edit *models.Edit, currentJSON []byte) (Staleness, error) {
	if edit == nil {
		return Staleness{}, fmt.Errorf("edit: a nil edit has no staleness")
	}

	original, err := payloadFields(edit, "old_data")
	if err != nil {
		return Staleness{}, err
	}
	proposed, err := payloadFields(edit, "new_data")
	if err != nil {
		return Staleness{}, err
	}
	if len(currentJSON) == 0 {
		// No current state supplied. Not stale is wrong, and stale is worse: report no conflicts
		// and let the caller decide, rather than inventing a verdict about data it does not have.
		return Staleness{}, nil
	}

	current := map[string]any{}
	if err := json.Unmarshal(currentJSON, &current); err != nil {
		return Staleness{}, fmt.Errorf("edit: parsing the current entity: %w", err)
	}

	// Only fields the edit PROPOSES to change are in scope. A field absent from both old and new
	// is one the author never mentioned.
	scope := make([]string, 0, len(proposed))
	for k := range proposed {
		if !isEmptyValue(proposed[k]) {
			scope = append(scope, k)
		}
	}
	// Removals: the field is in old and absent from new.
	for k := range original {
		if _, stillProposed := proposed[k]; !stillProposed && !isEmptyValue(original[k]) {
			scope = append(scope, k)
		}
	}
	sort.Strings(scope)

	var out Staleness
	for _, field := range scope {
		nowValue, present := current[field]

		// STALENESS IS ABOUT THE BASE MOVING, NOT ABOUT THE PROPOSAL DISAGREEING.
		//
		// The author wrote against `original`; the entity now holds `current`. Stale means those two
		// have parted company. It does NOT mean `current` differs from `proposed` -- of course it
		// does, that is what an edit IS, and testing for it would mark every single pending edit
		// stale, which is a warning nobody reads.
		//
		// The consequence is the one that matters: an edit whose field still holds exactly what the
		// author saw is still exactly as valid as it was when written, however different its
		// proposal is from the current value.
		moved := false
		if originalValue, hadOriginal := original[field]; hadOriginal && !isEmptyValue(originalValue) {
			// The author saw a real value. If the entity no longer holds that value, it moved.
			moved = !present || !jsonEqual(originalValue, nowValue)
		} else {
			// The author saw nothing here. If the field has since acquired a value, the base they
			// were working from has moved under them, whatever that value is.
			moved = present && !isEmptyValue(nowValue)
		}

		if moved {
			proposedValue := proposed[field]
			if isEmptyValue(proposedValue) {
				proposedValue = nil
			}
			if !present {
				nowValue = nil
			}
			out.Fields = append(out.Fields, StaleField{
				Field: field, Original: renderValue(original[field]),
				Proposed: renderValue(proposedValue), Current: renderValue(nowValue),
			})
		}
	}

	out.Stale = len(out.Fields) > 0
	return out, nil
}

// RebaseProposal is an offer to move an edit onto the entity's current values.
//
// A PROPOSAL, never an application. §7.26 phase A is explicit: an auto-rebase is a proposal, and
// any overlap with an applied change falls back to the three-way view. So this type can only ever
// describe what a rebase WOULD do — there is no method on it that performs one, deliberately.
type RebaseProposal struct {
	// Applicable is false when the edit must not be rebased, with a reason a person can read.
	Applicable bool
	// Reason explains the verdict in a sentence, including the refusal case.
	Reason string
	// Fields are the fields the rebase would carry over, sorted. Empty when not applicable.
	Fields []string
	// Stale carries the three-way detail for a human to resolve.
	Stale Staleness
}

// ProposeRebase decides whether an edit may be rebased onto the entity's current values.
//
// THE REFUSAL IS THE FEATURE. An edit whose fields overlap an applied change is NOT rebased, even
// when the values happen to agree, because "happens to agree now" is not a guarantee they will after
// the next apply. Silently resolving such a case is the failure phase A names: an auto-merge that
// resolves a conflict is worse than no auto-rebase, because the author cannot tell it happened.
//
// A NON-OVERLAPPING edit rebases. The applied change touched different fields, so carrying this
// edit's fields forward cannot clobber it — and an edit that is not stale at all needs no rebase, so
// it is reported as already current rather than as a proposal to do nothing.
func ProposeRebase(edit *models.Edit, currentJSON []byte, appliedFields []string) (RebaseProposal, error) {
	stale, err := AnalyseStaleness(edit, currentJSON)
	if err != nil {
		return RebaseProposal{}, err
	}

	if !stale.Stale {
		return RebaseProposal{
			Applicable: true,
			Reason:     "no field this edit touches has changed, so there is nothing to rebase",
			Fields:     nil,
		}, nil
	}

	if stale.Overlaps(appliedFields) {
		var names []string
		for _, f := range stale.Fields {
			names = append(names, f.Field)
		}
		sort.Strings(names)
		return RebaseProposal{
			Applicable: false,
			Reason: fmt.Sprintf(
				"an applied change touched %s, which this edit also touches; rebasing would "+
					"silently resolve that conflict, so the three-way view is the honest answer",
				strings.Join(names, ", ")),
			Fields: nil,
			Stale:  stale,
		}, nil
	}

	summary, err := SummariseEdit(edit)
	if err != nil {
		return RebaseProposal{}, err
	}
	return RebaseProposal{
		Applicable: true,
		Reason: fmt.Sprintf(
			"the applied change touched none of this edit's %d fields, so it can be carried onto "+
				"the current values", len(summary.Changes)),
		Fields: summary.ChangedFields(),
		Stale:  stale,
	}, nil
}

// ---------------------------------------------------------------- helpers

// payloadFields extracts one side of an edit's data as a flat field map.
//
// The payloads are stored as raw JSON with the shape {new_data, old_data}, so each side is decoded
// twice: once to find which side, once to read it. Doing it by key rather than by a
// target-type-specific accessor keeps this independent of the four edit payload types — which is
// what stops a new target type from silently having no summary.
func payloadFields(edit *models.Edit, side string) (map[string]any, error) {
	var wrapper map[string]json.RawMessage
	if err := json.Unmarshal(edit.Data, &wrapper); err != nil {
		return nil, fmt.Errorf("edit: parsing the edit payload: %w", err)
	}
	raw, ok := wrapper[side]
	if !ok || len(raw) == 0 || string(raw) == "null" {
		return map[string]any{}, nil
	}

	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, fmt.Errorf("edit: parsing %s: %w", side, err)
	}
	return fields, nil
}

// isEmptyValue reports whether a decoded JSON value counts as "not set".
//
// A field the edit does not mention, one set to null, and one set to an empty collection are all
// the same statement in this codebase — `omitempty` on every edit payload field — and treating them
// differently would report a change where the author expressed none.
func isEmptyValue(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.String:
		return rv.Len() == 0
	case reflect.Slice, reflect.Map:
		return rv.Len() == 0
	case reflect.Ptr, reflect.Interface:
		return rv.IsNil()
	default:
		return false
	}
}

// jsonEqual compares two decoded JSON values by their canonical form.
//
// Canonical rather than reflect.DeepEqual, because the two sides come from separate unmarshals and
// `1` decoded as float64(1) must equal `1.0` written by hand. DeepEqual on the decoded values would
// call those equal; DeepEqual on the RAW bytes would not, and re-encoding first is what makes the
// comparison about the value rather than about its spelling.
func jsonEqual(a, b any) bool {
	if isEmptyValue(a) && isEmptyValue(b) {
		return true
	}
	ab, err := json.Marshal(a)
	if err != nil {
		return false
	}
	bb, err := json.Marshal(b)
	if err != nil {
		return false
	}
	return string(ab) == string(bb)
}

// renderValue turns a decoded JSON value into something a person can read in a diff line.
//
// Strings unquoted because the surrounding sentence already supplies the quotes; JSON-encoded
// otherwise, because a nested object printed with %v is unreadable and a nested one is exactly what
// an edit payload's `details` field often is.
func renderValue(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	return string(b)
}
