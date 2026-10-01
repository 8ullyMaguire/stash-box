package edit

// The VERIFY apply path. Phase 3a (SPEC §7.24.1).
//
// This is the file that makes §7.24.1's central claim true rather than aspirational:
// an assertion reaches the database through the same consensus machinery as every
// other edit, so a curator's trust level governs it and a vote can revoke it.
//
// # It is a SEPARATE PROCESSOR, not a branch in the performer processor
//
// A VERIFY edit targets an entity but never modifies one, so it is dispatched by
// TARGET TYPE like any other edit and then does one thing. Putting it in
// performer.go as a fifth case would mean the performer processor -- whose job is
// diffing a PerformerEdit against a stored Performer -- had to know that some payloads
// carry no PerformerEdit at all. That is a nil-dereference waiting to happen, and the
// existing code already carries a comment about an operation mismatch reaching a
// processor as a nil dereference rather than a validation error (issue #729).
//
// # Why the edit's AUTHOR is the asserted_by, and never the applier
//
// The assertion belongs to whoever proposed it, and the APPLY runs later, on a queue,
// with a different user in context (often nobody). Reading the current user here would
// attribute every assertion to whoever happened to close the vote. §7.24.1's "no XP
// for asserting one on an entity you just edited" is enforced against this author.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/completion"
	"github.com/stashapp/stash-box/pkg/utils"
)

// completionEntityType maps an edit's target type onto the completion package's entity
// discriminator.
//
// Written as a switch over the two enums rather than comparing strings, because the two
// spell differently (TargetTypeEnum says "PERFORMER", completion says "performer") and a
// `strings.ToLower` would make a spelling drift in either enum silently produce "no such
// entity type" instead of a compile error.
//
// The default arm is a REFUSAL. An unmapped target type means an assertion nobody can
// score, and storing it would be a suppression that never applies — which looks exactly
// like a correct assertion from the contributor's side.
func completionEntityType(targetType string) (completion.EntityType, bool) {
	switch targetType {
	case models.TargetTypeEnumPerformer.String():
		return completion.EntityPerformer, true
	case models.TargetTypeEnumScene.String():
		return completion.EntityScene, true
	case models.TargetTypeEnumStudio.String():
		return completion.EntityStudio, true
	case models.TargetTypeEnumTag.String():
		return completion.EntityTag, true
	}
	return "", false
}

// validateVerifyFieldIsScored refuses a field the completion scorer does not measure.
//
// Checked against completion.Field.ValidFor rather than a list kept here, because a
// second list is a second source of truth for "which fields are scored" and would drift
// the moment a weight list changed — the exact bug completion's own ValidFor comment
// describes when it says a switch "would be a second source of truth for the same
// question".
func validateVerifyFieldIsScored(targetType, field string) error {
	entityType, ok := completionEntityType(targetType)
	if !ok {
		return fmt.Errorf("%w: %q is not a completable entity type",
			ErrVerifyEditFieldNotScored, targetType)
	}
	if !completion.Field(field).ValidFor(entityType) {
		return fmt.Errorf("%w: %q is not scored for a %s", ErrVerifyEditFieldNotScored, field, entityType)
	}
	return nil
}

// Errors this path can return, all sentinels.
//
// Validation errors rather than failures at apply time, because an apply failure
// happens after the voters have spent their vote on an edit that can never land — the
// same argument ErrPerformerAlreadyExists makes.
var (
	// ErrVerifyEditNeedsAPayload means the edit has no VerifyEditData. An apply that
	// fell through to a normal field-diff here would find an empty diff and either
	// silently succeed (the assertion never happens, and the edit looks applied) or
	// fail with a confusing "no changes".
	ErrVerifyEditNeedsAPayload = errors.New("verify edit carries no verified-unknown payload")

	// ErrVerifyEditUnknownReasonCode means the payload's reason code is not in this
	// build's vocabulary. Refused rather than defaulted; see models.IsValidVerifyReasonCode.
	ErrVerifyEditUnknownReasonCode = errors.New("verify edit carries an unrecognised reason code")

	// ErrVerifyEditNeedsAField means the payload names no field, so there is nothing
	// to assert about.
	ErrVerifyEditNeedsAField = errors.New("verify edit names no field")

	// ErrVerifyEditFieldNotScored means the field is not one this entity type is
	// scored on. A suppression of a field that is not scored is a no-op that looks like
	// a success, so it is refused rather than stored.
	ErrVerifyEditFieldNotScored = errors.New("verify edit names a field this entity type is not scored on")
)

// VerifyEditProcessor applies a VERIFY edit.
type VerifyEditProcessor struct {
	mutator
}

// Verify builds a processor for a VERIFY edit.
//
// Named for the operation, not for a target type: a VERIFY edit's target type says
// which entity the field belongs to, and the same processor handles all four.
func Verify(ctx context.Context, q *queries.Queries, edit *models.Edit) *VerifyEditProcessor {
	return &VerifyEditProcessor{
		mutator{
			context: ctx,
			queries: q,
			edit:    edit,
		},
	}
}

// CreateVerifyEdit submits a new VERIFY edit.
//
// It is its own entry point rather than a case inside CreatePerformerEdit and its three
// siblings, and that is the honest shape: a VERIFY edit's input is a field and a reason
// code, not an entity payload. Routing it through the four typed inputs would mean
// inventing a PerformerEditInput whose Details were all nil and whose operation was
// VERIFY -- a value that is valid to construct and describes nothing.
//
// The join row is still written, because `apply` reads the target from the per-type
// table and an assertion with no target is not an assertion about anything.
//
// Everything the caller could get wrong is validated BEFORE the edit row exists, so a
// rejected assertion leaves no pending edit for a reviewer to wonder about.
func (s *Edit) CreateVerifyEdit(ctx context.Context, input models.VerifyEditInput) (*models.Edit, error) {
	currentUser := auth.GetCurrentUser(ctx)

	if err := validateVerifyEditInput(input); err != nil {
		return nil, err
	}

	editID := uuid.Must(uuid.NewV7())
	targetType := targetTypeForVerifyEntityType(input.EntityType)

	newEdit := models.NewEdit(editID, currentUser.ID, targetType, &models.EditInput{
		Operation: models.OperationEnumVerify,
		Comment:   input.Comment,
	})

	if err := newEdit.SetData(models.VerifyEditData{
		EntityType: input.EntityType,
		Field:      input.Field,
		ReasonCode: input.ReasonCode,
		SourceID:   input.SourceID,
	}); err != nil {
		return nil, err
	}

	var created *models.Edit
	err := s.withTxn(func(tx *queries.Queries) error {
		p := Verify(ctx, tx, newEdit)

		row, err := p.CreateEdit()
		if err != nil {
			return err
		}
		created = row

		if err := p.CreateVerifyJoin(input); err != nil {
			return err
		}

		return p.CreateComment(currentUser.ID, input.Comment)
	})
	if err != nil {
		return nil, err
	}

	return created, nil
}

// targetTypeForVerifyEntityType maps the input's entity type onto a target type.
func targetTypeForVerifyEntityType(entityType string) models.TargetTypeEnum {
	// Compared as STRINGS, not as completion.EntityType constants: entityType arrives
	// as a string (models cannot import completion -- see VerifyEditInput), and
	// comparing a string against a typed constant does not compile. The values are the
	// same four words, and completionEntityType is the one place that maps between the
	// two vocabularies.
	switch entityType {
	case string(completion.EntityPerformer):
		return models.TargetTypeEnumPerformer
	case string(completion.EntityScene):
		return models.TargetTypeEnumScene
	case string(completion.EntityStudio):
		return models.TargetTypeEnumStudio
	case string(completion.EntityTag):
		return models.TargetTypeEnumTag
	}
	// Unreachable: validateVerifyEditInput refuses an unknown entity type before this
	// is called. Returning the zero value rather than panicking means an unmapped type
	// becomes a create that the validator then rejects, not a crash in somebody's
	// request.
	return models.TargetTypeEnum("")
}

// CreateVerifyJoin writes the per-type row that records what the edit is about.
//
// Without it `apply` cannot find the target and the apply fails AFTER the voters spent
// their vote, which is the worst moment to discover a missing row.
func (m *VerifyEditProcessor) CreateVerifyJoin(input models.VerifyEditInput) error {
	if input.EntityID == uuid.Nil {
		return fmt.Errorf("%w: the edit names no entity", ErrVerifyEditNeedsAPayload)
	}
	// Routed to one of four identical queries rather than a CASE in SQL, because the
	// table name cannot be a bind parameter and a CASE-based INSERT needs the target
	// type passed separately -- which is the disagreement this exists to prevent.
	//
	// The four guards compare against the EDIT's own uppercase target_type -- that is
	// the edits column, whose vocabulary is TargetTypeEnum. The assertion table's
	// lowercase spelling is a different column and is not involved here.
	//
	// Every query is `SELECT ... FROM edits WHERE id = $1 AND target_type = '...'`, so
	// a caller that passed a mismatched pair writes NO row at all rather than a wrong
	// one. A silent no-op is caught by apply() failing to find a target, which names
	// the cause; a wrong-but-present row would be found by GetEditTargetID returning an
	// entity of the wrong type, which names nothing useful.
	editID, targetID := m.edit.ID, input.EntityID
	switch completionEntity, _ := completionEntityType(m.edit.TargetType); completionEntity {
	case completion.EntityPerformer:
		return m.queries.CreateVerifiedEditTarget(m.context, queries.CreateVerifiedEditTargetParams{
			ID: editID, PerformerID: targetID,
		})
	case completion.EntityScene:
		return m.queries.CreateVerifiedEditTargetScene(m.context, queries.CreateVerifiedEditTargetSceneParams{
			ID: editID, SceneID: targetID,
		})
	case completion.EntityStudio:
		return m.queries.CreateVerifiedEditTargetStudio(m.context, queries.CreateVerifiedEditTargetStudioParams{
			ID: editID, StudioID: targetID,
		})
	case completion.EntityTag:
		return m.queries.CreateVerifiedEditTargetTag(m.context, queries.CreateVerifiedEditTargetTagParams{
			ID: editID, TagID: targetID,
		})
	default:
		return fmt.Errorf("%w: %q is not a completable entity type",
			ErrVerifyEditFieldNotScored, m.edit.TargetType)
	}
}

// validateVerifyEditInput refuses what must not become a pending edit.
//
// All of it before any row is written: a pending edit nobody can apply is worse than a
// rejected request, because it occupies the review queue and its author waits on a vote
// that will never resolve.
func validateVerifyEditInput(input models.VerifyEditInput) error {
	if input.EntityID == uuid.Nil {
		return fmt.Errorf("%w: the edit names no entity", ErrVerifyEditNeedsAPayload)
	}
	if input.Field == "" {
		return ErrVerifyEditNeedsAField
	}
	if !models.IsValidVerifyReasonCode(input.ReasonCode) {
		return fmt.Errorf("%w: %q", ErrVerifyEditUnknownReasonCode, input.ReasonCode)
	}
	// Normalise ONCE, here, from the input's vocabulary to the edit's.
	//
	// The input carries "performer" (lowercase) because that is the scorer's spelling;
	// the edit's target type is "PERFORMER" because that is TargetTypeEnum's. So the
	// field check is made against the target type the edit WILL carry, which is both
	// the value stored and the vocabulary completionEntityType speaks.
	//
	// Validating the raw input value instead failed every valid request with
	// `"performer" is not a completable entity type` -- a message that sends a reader
	// looking for a missing registration rather than for a case mismatch, and that
	// names the one word in the request which was correct.
	targetType := targetTypeForVerifyEntityType(input.EntityType)
	if targetType == models.TargetTypeEnum("") {
		return fmt.Errorf("%w: %q is not a completable entity type",
			ErrVerifyEditFieldNotScored, input.EntityType)
	}
	return validateVerifyFieldIsScored(targetType.String(), input.Field)
}

// Edit records the assertion's intent on a DRAFT edit.
//
// There is deliberately nothing to write here. The assertion table holds only APPLIED
// assertions (see completion.AssertVerifiedUnknown), so a draft verify edit has nothing
// to persist and the payload already lives in the edit's own JSONB `data` column. A
// draft is already durable and already revisable through AmendEdit.
//
// The method exists to satisfy the processor contract, and saying so here is better
// than leaving an empty function whose emptiness looks like an oversight.
func (m *VerifyEditProcessor) Edit(input models.SceneEditInput, inputArgs utils.ArgumentsQuery, update bool) error {
	return nil
}

// payload decodes and validates the edit's VerifyEditData.
//
// Validation lives HERE rather than at the GraphQL edge, because an edit can also be
// constructed by the bot path (validateBotEdit) and by any future importer, and a
// check only on the GraphQL input type is a check one of those bypasses.
func (m *VerifyEditProcessor) payload() (*models.VerifyEditData, error) {
	var data models.VerifyEditData
	if err := json.Unmarshal(m.edit.Data, &data); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrVerifyEditNeedsAPayload, err)
	}
	if data.Field == "" {
		return nil, ErrVerifyEditNeedsAField
	}
	if !models.IsValidVerifyReasonCode(data.ReasonCode) {
		return nil, fmt.Errorf("%w: %q", ErrVerifyEditUnknownReasonCode, data.ReasonCode)
	}
	return &data, nil
}

// apply writes the assertion.
//
// It reads the entity type from the EDIT's target_type rather than from the payload's
// entity_type, and this is not a style choice. The edit's target type is what the
// consensus vote was about and what the reviewer saw; a payload that disagreed would
// let an edit appear to concern a performer while asserting something about a scene.
// When they disagree the payload loses — so the answer is visible rather than silent.
func (m *VerifyEditProcessor) apply() error {
	data, err := m.payload()
	if err != nil {
		return err
	}

	// The payload and the target type are compared CASE-INSENSITIVELY, because they are
	// the same word in two vocabularies: the input carries "performer" (the scorer's
	// spelling) and TargetTypeEnum carries "PERFORMER". Comparing them exactly refused
	// every valid edit, and the failure only surfaced as a modbot comment saying
	// `payload says "performer" but the edit targets "PERFORMER"` -- which reads like a
	// data-integrity alarm and is in fact a spelling difference.
	//
	// Case-insensitive equality is the right check here rather than normalising one
	// side at write time, because an edit is durable: a row written before a spelling
	// change must still apply, and EqualFold says so without a migration.
	entityType := m.edit.TargetType
	if data.EntityType != "" && !strings.EqualFold(data.EntityType, entityType) {
		return fmt.Errorf("%w: payload says %q but the edit targets %q",
			ErrVerifyEditFieldNotScored, data.EntityType, entityType)
	}

	// The field must be one this entity type is actually scored on, or the assertion
	// would be stored and never read — a suppression nobody can observe. Checked
	// against the completion package's own list rather than a second list here.
	if err := validateVerifyFieldIsScored(entityType, data.Field); err != nil {
		return err
	}

	entityID, err := m.targetID()
	if err != nil {
		return err
	}

	author, err := m.assertedBy()
	if err != nil {
		return err
	}

	id := uuid.Must(uuid.NewV7())

	var sourceID *uuid.UUID
	if data.SourceID != nil {
		parsed, err := uuid.FromString(*data.SourceID)
		if err != nil {
			return fmt.Errorf("%w: source_id %q is not a uuid: %v",
				ErrVerifyEditNeedsAPayload, *data.SourceID, err)
		}
		sourceID = &parsed
	}

	// The stored entity_type is LOWERCASE, and that is the house convention rather than
	// a preference: 77_add_elo_ratings seeds `'performer'` and elo's writers pass
	// string(e.Type) unlowercased because that enum is already lowercase.
	//
	// Storing the edit's own "PERFORMER" here failed with
	//
	//	violates check constraint "field_verification_state_entity_type_known"
	//
	// which is the schema doing its job: a polymorphic column that spells its keys two
	// ways is a column where COUNT(DISTINCT user_id) and an equality check disagree
	// about whether two rows are the same entity. So the edit's uppercase spelling is
	// the thing that changes, not the constraint.
	storedType := strings.ToLower(entityType)

	_, err = m.queries.CreateFieldVerification(m.context, queries.CreateFieldVerificationParams{
		ID:         id,
		EntityType: storedType,
		EntityID:   entityID,
		// The stored path is composed HERE, and this is the only place that knows both
		// spellings: the edit payload carries a bare field name, the column carries
		// "<entity_type>.<field>".
		Field:      storedType + "." + data.Field,
		ReasonCode: data.ReasonCode,
		// The edit's AUTHOR, never the current user. See the file comment.
		AssertedBy: author,
		SourceID:   uuid.NullUUID{UUID: derefOrNil(sourceID), Valid: sourceID != nil},
	})
	return err
}

// targetID is the entity the edit concerns.
//
// GetEditTargetID, not a field on the edit, because the edit carries no target: the
// target lives in the per-type join table (performer_edits, scene_edits, ...) that the
// Create*Edit paths fill. models.Edit has TargetType but no TargetID, so reading one
// would be a compile error rather than a silent nil.
func (m *VerifyEditProcessor) targetID() (uuid.UUID, error) {
	res, err := m.queries.GetEditTargetID(m.context, m.edit.ID)
	if err != nil {
		return uuid.Nil, err
	}
	if res.ID.IsNil() {
		return uuid.Nil, fmt.Errorf("%w: the edit names no entity", ErrVerifyEditNeedsAPayload)
	}
	return res.ID, nil
}

// assertedBy is the edit's author.
//
// The edits table's user_id is nullable (ON DELETE SET NULL), so an edit whose author
// was deleted has no author. That is refused rather than defaulted: an assertion with
// no author is unverifiable and unappealable, and §7.24.1's whole adaptation rests on
// an assertion being attributable to a person whose trust level governs it.
// derefOrNil returns the value behind p, or uuid.Nil.
//
// Written rather than inlining `*sourceID` because the inline form panics on nil, and
// a nil source is the COMMON case here: §7.24.1's assertion is "I looked and there is
// nothing", which legitimately has no source. Requiring one would push contributors to
// invent a URL, which is the fabrication the whole feature exists to prevent.
func derefOrNil(p *uuid.UUID) uuid.UUID {
	if p == nil {
		return uuid.Nil
	}
	return *p
}

// assertedBy returns the edit's author.
//
// The edits table's user_id is nullable (ON DELETE SET NULL), so an edit whose author
// was deleted has no author. That is refused rather than defaulted: an assertion with
// no author is unverifiable and unappealable, and §7.24.1's whole adaptation rests on
// an assertion being attributable to a person whose trust level governs it.
func (m *VerifyEditProcessor) assertedBy() (uuid.UUID, error) {
	if !m.edit.UserID.Valid {
		return uuid.Nil, fmt.Errorf("%w: the edit has no author", ErrVerifyEditNeedsAPayload)
	}
	return m.edit.UserID.UUID, nil
}
