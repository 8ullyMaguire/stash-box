package api

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/dataloader"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/service/edit"
	"github.com/stashapp/stash-box/pkg/utils"
)

type editResolver struct{ *Resolver }

func (r *editResolver) ID(ctx context.Context, obj *models.Edit) (string, error) {
	return obj.ID.String(), nil
}

func (r *editResolver) User(ctx context.Context, obj *models.Edit) (*models.User, error) {
	if obj.UserID.UUID.IsNil() {
		return nil, nil
	}

	return dataloader.For(ctx).UserByID.Load(obj.UserID.UUID)
}

func (r *editResolver) Created(ctx context.Context, obj *models.Edit) (*time.Time, error) {
	return &obj.CreatedAt, nil
}

func (r *editResolver) Updated(ctx context.Context, obj *models.Edit) (*time.Time, error) {
	return obj.UpdatedAt, nil
}

func (r *editResolver) Closed(ctx context.Context, obj *models.Edit) (*time.Time, error) {
	return obj.ClosedAt, nil
}

func (r *editResolver) Expires(ctx context.Context, obj *models.Edit) (*time.Time, error) {
	if obj.Status != models.VoteStatusEnumPending.String() {
		return nil, nil
	}

	var votes []models.EditVote
	if obj.IsDestructive() {
		var err error
		votes, err = dataloader.For(ctx).EditVotesByID.Load(obj.ID)
		if err != nil {
			return nil, err
		}
	}

	return r.services.Edit().ExpiryTime(obj, votes), nil
}

func (r *editResolver) Passing(ctx context.Context, obj *models.Edit) (*bool, error) {
	if obj.Status != models.VoteStatusEnumPending.String() {
		return nil, nil
	}

	passing := r.services.Edit().Passing(obj)
	return &passing, nil
}

func (r *editResolver) Target(ctx context.Context, obj *models.Edit) (models.EditTarget, error) {
	var operation models.OperationEnum
	var status models.VoteStatusEnum
	utils.ResolveEnumString(obj.Operation, &operation)
	utils.ResolveEnumString(obj.Status, &status)
	if operation == models.OperationEnumCreate && status != models.VoteStatusEnumAccepted && status != models.VoteStatusEnumImmediateAccepted {
		return nil, nil
	}

	return r.services.Edit().GetEditTarget(ctx, obj.ID)
}

func (r *editResolver) TargetType(ctx context.Context, obj *models.Edit) (models.TargetTypeEnum, error) {
	var ret models.TargetTypeEnum
	if !utils.ResolveEnumString(obj.TargetType, &ret) {
		return "", nil
	}

	return ret, nil
}

func (r *editResolver) MergeSources(ctx context.Context, obj *models.Edit) ([]models.EditTarget, error) {
	editData := obj.GetData()
	if editData == nil {
		return nil, nil
	}

	if len(editData.MergeSources) == 0 {
		return nil, nil
	}

	return r.services.Edit().GetMergeSources(ctx, editData.MergeSources, obj.TargetType)
}

func (r *editResolver) Operation(ctx context.Context, obj *models.Edit) (models.OperationEnum, error) {
	var ret models.OperationEnum
	if !utils.ResolveEnumString(obj.Operation, &ret) {
		return "", nil
	}

	return ret, nil
}

func (r *editResolver) Details(ctx context.Context, obj *models.Edit) (models.EditDetails, error) {
	var ret models.EditDetails
	var targetType models.TargetTypeEnum
	utils.ResolveEnumString(obj.TargetType, &targetType)

	switch targetType {
	case models.TargetTypeEnumTag:
		tagData, err := obj.GetTagData()
		if err != nil {
			return nil, err
		}
		if tagData.New != nil {
			tagData.New.EditID = obj.ID
		}
		ret = tagData.New
	case models.TargetTypeEnumPerformer:
		performerData, err := obj.GetPerformerData()
		if err != nil {
			return nil, err
		}
		if performerData.New != nil {
			performerData.New.EditID = obj.ID
		}
		ret = performerData.New
	case models.TargetTypeEnumStudio:
		studioData, err := obj.GetStudioData()
		if err != nil {
			return nil, err
		}
		if studioData.New != nil {
			studioData.New.EditID = obj.ID
		}
		ret = studioData.New
	case models.TargetTypeEnumScene:
		sceneData, err := obj.GetSceneData()
		if err != nil {
			return nil, err
		}
		if sceneData.New != nil {
			sceneData.New.EditID = obj.ID
		}
		ret = sceneData.New
	}

	return ret, nil
}

func (r *editResolver) OldDetails(ctx context.Context, obj *models.Edit) (models.EditDetails, error) {
	var ret models.EditDetails
	var targetType models.TargetTypeEnum
	utils.ResolveEnumString(obj.TargetType, &targetType)

	switch targetType {
	case models.TargetTypeEnumTag:
		tagData, err := obj.GetTagData()
		if err != nil {
			return nil, err
		}
		ret = tagData.Old
	case models.TargetTypeEnumPerformer:
		performerData, err := obj.GetPerformerData()
		if err != nil {
			return nil, err
		}
		ret = performerData.Old
	case models.TargetTypeEnumStudio:
		studioData, err := obj.GetStudioData()
		if err != nil {
			return nil, err
		}
		ret = studioData.Old
	case models.TargetTypeEnumScene:
		sceneData, err := obj.GetSceneData()
		if err != nil {
			return nil, err
		}
		ret = sceneData.Old
	}

	return ret, nil
}

func (r *editResolver) Comments(ctx context.Context, obj *models.Edit) ([]models.EditComment, error) {
	return dataloader.For(ctx).EditCommentsByEditID.Load(obj.ID)
}

func (r *editResolver) Votes(ctx context.Context, obj *models.Edit) ([]models.EditVote, error) {
	return dataloader.For(ctx).EditVotesByID.Load(obj.ID)
}

func (r *editResolver) Status(ctx context.Context, obj *models.Edit) (models.VoteStatusEnum, error) {
	var ret models.VoteStatusEnum
	if !utils.ResolveEnumString(obj.Status, &ret) {
		return "", nil
	}

	return ret, nil
}

func (r *editResolver) Options(ctx context.Context, obj *models.Edit) (*models.PerformerEditOptions, error) {
	if obj.TargetType == models.TargetTypeEnumPerformer.String() {
		data, err := obj.GetPerformerData()
		if err != nil {
			return nil, err
		}

		options := models.PerformerEditOptions{
			SetMergeAliases:  data.SetMergeAliases,
			SetModifyAliases: data.SetModifyAliases,
		}
		return &options, nil
	}
	return nil, nil
}

func (r *editResolver) Destructive(ctx context.Context, obj *models.Edit) (bool, error) {
	return obj.IsDestructive(), nil
}

func (r *editResolver) Updatable(ctx context.Context, obj *models.Edit) (bool, error) {
	// ANONYMOUS GETS `false`, WHICH IS A TRUE STATEMENT. This is a FIELD resolver on Edit, so it runs
	// whenever an edit appears in any query the viewer can reach, and `user` is nil for an anonymous one.
	// "May this viewer edit it?" has the answer "no" when there is no viewer — as opposed to `findDrafts`,
	// where the nil had to be an error, because that one returns DATA rather than a judgement.
	//
	// Returning an error instead would break the whole surrounding query for a legitimate anonymous read.
	user := auth.GetCurrentUser(ctx)
	if user == nil || user.ID != obj.UserID.UUID {
		return false, nil
	}

	if obj.UpdateCount >= config.GetEditUpdateLimit() {
		return false, nil
	}

	if obj.Operation == models.OperationEnumDestroy.String() {
		return false, nil
	}

	return true, nil
}

// ---------------------------------------------------------------- edit diff, staleness, rebase

// Diff reports what the edit changes, one line per field.
//
// Read from the edit's own recorded values, so it cannot disagree with the edit the votes were
// cast on. An edit whose payload cannot be read yields no lines rather than an error: a diff is
// supplementary, and failing the whole query over it would be worse than an empty one.
func (r *editResolver) Diff(ctx context.Context, obj *models.Edit) ([]models.EditDiffLine, error) {
	summary, err := edit.SummariseEdit(obj)
	if err != nil {
		return []models.EditDiffLine{}, nil
	}

	describes := summary.Describes()
	// Describes is index-aligned with Changes -- it is built by one pass over the same slice -- so
	// the pairing by index is safe. Guarded anyway, because an out-of-range panic on a read path is
	// a crash in someone's face for a cosmetic field.
	out := make([]models.EditDiffLine, 0, len(summary.Changes))
	for i, c := range summary.Changes {
		line := models.EditDiffLine{
			Field:     c.Field,
			Direction: directionEnum(c.Direction),
			OldValue:  c.Old,
			NewValue:  c.New,
		}
		if i < len(describes) {
			line.Description = describes[i]
		}
		out = append(out, line)
	}
	return out, nil
}

// Stale reports whether the edit is still true of the entity it targets.
//
// NULL rather than false when the current state cannot be established -- a deleted target, a
// create with no target, or an unreadable payload. `false` would be a claim that the edit is
// still valid, and the one thing this resolver must not do is make that claim without evidence.
func (r *editResolver) Stale(ctx context.Context, obj *models.Edit) (*models.EditStaleness, error) {
	current, ok, err := r.currentTargetJSON(ctx, obj)
	if err != nil {
		return nil, nil
	}
	if !ok {
		return nil, nil
	}

	stale, err := edit.AnalyseStaleness(obj, current)
	if err != nil {
		return nil, nil
	}

	out := &models.EditStaleness{
		Stale:  stale.Stale,
		Fields: make([]models.EditStaleField, 0, len(stale.Fields)),
	}
	for _, f := range stale.Fields {
		out.Fields = append(out.Fields, models.EditStaleField{
			Field:       f.Field,
			Original:    f.Original,
			Proposed:    f.Proposed,
			Current:     f.Current,
			Description: describeStale(f),
		})
	}
	return out, nil
}

// Rebase reports whether the edit may be carried onto the entity's current values.
//
// A PROPOSAL. Nothing here performs a rebase, and the refusal carries the field names so a person
// can resolve the conflict themselves rather than being told only that a conflict exists.
func (r *editResolver) Rebase(ctx context.Context, obj *models.Edit) (*models.EditRebaseProposal, error) {
	current, ok, err := r.currentTargetJSON(ctx, obj)
	if err != nil || !ok {
		return nil, nil
	}

	// A PENDING edit has no applied change behind it -- that is what pending means -- so there is
	// nothing that could conflict, and the overlap check has no input.
	//
	// I first wrote this to pass "*" for a MERGE or DESTROY, on the theory that those touch
	// everything. That was wrong twice over: a pending merge has also applied nothing, and "*" is
	// not a field name, so `Overlaps` -- which compares exact names -- would have found NO overlap
	// and granted the rebase it was meant to refuse. A wildcard that no code honours is worse than
	// no wildcard, because it looks like a safeguard.
	//
	// The honest input is the empty list, and the refusal this surface cannot express is the one
	// that needs a real applied-change record. `ProposeRebase` takes `appliedFields` for exactly
	// that, and until a caller has one, an empty list is the truthful value rather than a fiction.
	prop, perr := edit.ProposeRebase(obj, current, nil)
	if perr != nil {
		return nil, nil
	}

	out := &models.EditRebaseProposal{
		Applicable: prop.Applicable,
		Reason:     prop.Reason,
		Fields:     prop.Fields,
	}
	if out.Fields == nil {
		out.Fields = []string{}
	}
	return out, nil
}

// currentTargetJSON reads the live entity in the same field names the edit payload uses.
//
// Returns ok=false when there is no meaningful current state: a CREATE has no target, and an
// APPLIED or CLOSED edit is no longer a candidate for staleness at all. Both are "not applicable",
// which is different from "current and unchanged".
func (r *editResolver) currentTargetJSON(ctx context.Context, obj *models.Edit) ([]byte, bool, error) {
	var status models.VoteStatusEnum
	utils.ResolveEnumString(obj.Status, &status)
	if status != models.VoteStatusEnumPending {
		// Applied, rejected or closed: the entity it described is history.
		return nil, false, nil
	}

	target, err := r.services.Edit().GetEditTarget(ctx, obj.ID)
	if err != nil || target == nil {
		return nil, false, err
	}

	// The payload struct, not the live model: its JSON tags are the field names the edit recorded,
	// which is the whole basis of the comparison. Marshalling the live Performer directly would
	// work for scalars but the relationship fields have different shapes.
	payload := payloadForTarget(target)
	if payload == nil {
		return nil, false, nil
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, false, err
	}
	return raw, true, nil
}

// payloadForTarget converts a live entity into the edit payload shape.
func payloadForTarget(target models.EditTarget) any {
	switch t := target.(type) {
	case *models.Performer:
		return livePerformerToEditPayload(t)
	case *models.Scene:
		return liveSceneToEditPayload(t)
	case *models.Studio:
		return liveStudioToEditPayload(t)
	case *models.Tag:
		return liveTagToEditPayload(t)
	}
	return nil
}

// directionEnum maps the service's direction onto the schema enum.
func directionEnum(d edit.ChangeDirection) models.EditChangeDirection {
	switch d {
	case edit.DirectionAdded:
		return models.EditChangeDirectionAdded
	case edit.DirectionRemoved:
		return models.EditChangeDirectionRemoved
	default:
		return models.EditChangeDirectionChanged
	}
}

// describeStale renders one conflict as a sentence a person can read.
func describeStale(f edit.StaleField) string {
	if f.Proposed == "" {
		return fmt.Sprintf("cleared %s, which now holds %q", f.Field, f.Current)
	}
	if f.Current == "" {
		return fmt.Sprintf("set %s to %q, which the entity no longer has", f.Field, f.Proposed)
	}
	return fmt.Sprintf("changed %s from %q to %q, but the edit proposes %q",
		f.Field, f.Original, f.Current, f.Proposed)
}

// ImageDiff reports the image membership change this edit proposes, and whether it still holds.
//
// NULL when the edit carries no image proposal -- most edits do not -- so the absence means "not
// applicable", not "unchanged". An edit that genuinely proposes no image change reports
// `unchanged: true` instead, and the difference is worth keeping: one is a claim, the other is an
// admission.
func (r *editResolver) ImageDiff(ctx context.Context, obj *models.Edit) (*models.EditImageDiff, error) {
	// Cheap pre-check from the payload alone, so an edit with no image work never pays for a
	// target fetch. Reading the stored payload is the same source the diff itself uses.
	proposal, err := edit.ImageDiffFor(obj, nil)
	if err != nil {
		return nil, nil
	}
	if !proposal.Any() {
		return nil, nil
	}

	var status models.VoteStatusEnum
	utils.ResolveEnumString(obj.Status, &status)
	if status != models.VoteStatusEnumPending {
		// The entity it described is history; there is no current set to compare against.
		return nil, nil
	}

	current, ok, err := r.currentImageIDs(ctx, obj)
	if err != nil || !ok {
		return nil, nil
	}

	d, err := edit.ImageDiffFor(obj, current)
	if err != nil {
		return nil, nil
	}

	// The uuids go through as-is. My first version rendered them with idStrings() on the theory
	// that the schema wanted strings; the generated field is []uuid.UUID, because the ID scalar
	// marshals from the value itself. So the conversion was not merely unnecessary, it was the
	// wrong type -- and a conversion that looks reasonable is how a wrong-type bug ships.
	return &models.EditImageDiff{
		Added:              d.Added,
		Removed:            d.Removed,
		AlreadyPresent:     d.AlreadyPresent,
		RemovedAlreadyGone: d.RemovedAlreadyGone,
		Unchanged:          d.Unchanged,
	}, nil
}

// currentImageIDs reads the entity's present image membership through the dataloader.
//
// ok=false when the target or its type has no image concept -- notably a TAG, which carries no
// images and for which no loader exists. That is reported as "no current set" rather than an empty
// set, so a tag edit yields no image diff instead of claiming its images are unchanged.
func (r *editResolver) currentImageIDs(ctx context.Context, obj *models.Edit) ([]uuid.UUID, bool, error) {
	target, err := r.services.Edit().GetEditTarget(ctx, obj.ID)
	if err != nil || target == nil {
		return nil, false, err
	}

	dl := dataloader.For(ctx)
	switch t := target.(type) {
	case *models.Scene:
		ids, err := dl.SceneImageIDsByID.Load(t.ID)
		return ids, true, err
	case *models.Performer:
		ids, err := dl.PerformerImageIDsByID.Load(t.ID)
		return ids, true, err
	case *models.Studio:
		ids, err := dl.StudioImageIDsByID.Load(t.ID)
		return ids, true, err
	}
	return nil, false, nil
}

// (idStrings is gone: the generated model takes []uuid.UUID, not []string. See ImageDiff.)
