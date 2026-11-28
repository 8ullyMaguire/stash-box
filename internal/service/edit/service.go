package edit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/converter"
	"github.com/stashapp/stash-box/internal/gates"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/models/validator"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/access"
	"github.com/stashapp/stash-box/internal/service/errutil"
	"github.com/stashapp/stash-box/internal/service/loadutil"
	"github.com/stashapp/stash-box/internal/service/trust"
	"github.com/stashapp/stash-box/pkg/logger"
	"github.com/stashapp/stash-box/pkg/utils"
)

var ErrUnauthorizedUpdate = fmt.Errorf("only the creator can update edits")
var ErrUpdateClosedEdit = fmt.Errorf("only pending edits can be updated")
var ErrClosedEdit = fmt.Errorf("votes can only be cast on pending edits")
var ErrDuplicateGuestVote = fmt.Errorf("this guest has already voted on this edit")
var ErrUnauthorizedBot = fmt.Errorf("you do not have permission to submit bot edits")
var ErrUpdateLimit = fmt.Errorf("edit update limit reached")
var ErrSceneDraftRequired = fmt.Errorf("scenes have to be submitted through drafts")
var ErrPendingEdit = fmt.Errorf("cannot delete pending edit - only closed edits can be deleted")
var ErrAmendPendingEdit = fmt.Errorf("cannot amend pending edit - only closed edits can be amended")
var ErrNoChangesToAmend = fmt.Errorf("must specify at least one field or item to remove")
var ErrAmendEmptyResult = fmt.Errorf("cannot remove all fields - edit must retain some content")
var ErrHidePrimaryComment = fmt.Errorf("cannot hide the edit's primary comment")
var ErrUnauthorizedDraft = fmt.Errorf("you do not have permission to delete this draft")

// destroySubmittedDraft deletes the draft an edit was submitted from, but
// only if it belongs to userID. A missing draft is ignored so that stale
// draft ids from clients remain non-fatal; a foreign-owned draft fails the
// submission.
func destroySubmittedDraft(ctx context.Context, tx *queries.Queries, draftID uuid.UUID, userID uuid.UUID) error {
	draft, err := tx.FindDraft(ctx, draftID)
	if err != nil {
		return errutil.IgnoreNotFound(err)
	}

	if draft.UserID != userID {
		return ErrUnauthorizedDraft
	}

	return tx.DeleteDraft(ctx, draftID)
}

// Edit handles edit-related operations
type Edit struct {
	queries *queries.Queries
	withTxn queries.WithTxnFunc
	trust   *trust.Trust
}

// NewEdit creates a new edit service
func NewEdit(queries *queries.Queries, withTxn queries.WithTxnFunc, trustSvc *trust.Trust) *Edit {
	return &Edit{
		queries: queries,
		withTxn: withTxn,
		trust:   trustSvc,
	}
}

// recordTrustEvent logs one trust event for a closed edit.
//
// This is the ONLY place an edit produces trust, and it is called from exactly
// two funnels: ApplyEdit (the edit was applied) and CloseEdit (it was closed
// without being applied). Every other caller -- an immediate accept from a
// moderator, a vote that tips the tally, the cron sweep that closes expired
// edits -- reaches trust through those two, which is what keeps a user earning
// level 4 from a path that was never wired.
//
// Three kinds of edit deliberately earn nothing, and the reasons matter:
//
//   - Bot edits. A bot edit is machine-generated and auto-applied; the human
//     did not curate anything. If these counted, a bot could farm level 4 and
//     unlock content viewing, which is precisely the attack the steep part of
//     the level curve exists to prevent.
//   - Failed applies (edit.Fail()). That is our bug, not the author's quality.
//   - CANCELED, which is the author withdrawing their own edit. Charging for
//     that would punish a decision we explicitly support.
//
// Errors are logged and swallowed. By the time this runs the edit has already
// been applied to the archive, and there is no unapply path, so failing the
// request would leave the metadata changed and the trust unrecorded with no way
// to retry. A lost trust event is recoverable from the edits table; a silently
// reverted applied edit is not. The same reasoning as PromoteUserVoteRights.
func (s *Edit) recordTrustEvent(ctx context.Context, edit *models.Edit, kind trust.KindEnum, delta int) {
	if s.trust == nil {
		// Only reachable if a caller wired Edit without Trust. Guard rather than
		// panic: a missing reputation side-effect must not break curation.
		logger.Errorf("trust service not wired into edit service; %s event for edit %s not recorded", kind, edit.ID)
		return
	}
	if !edit.UserID.Valid {
		// An edit with no author cannot earn anyone trust.
		return
	}
	if edit.Bot {
		return
	}

	// SPEC §7.24.1: "No XP for asserting one on an entity you just edited. Otherwise
	// verified-unknown becomes the cheapest XP-per-minute farm in the system."
	//
	// The ruling lives in verified_unknown_xp.go; what belongs HERE is the question it needs
	// answered, and the reason it is asked at this funnel rather than at a call site: an immediate
	// moderator accept, a vote that tips the tally and the cron sweep closing an expired edit all
	// arrive through ApplyEdit, and the sweep runs unattended -- so a rule written at one accept
	// path would be the one the unattended path silently mispays.
	//
	// This is checked BEFORE RecordEvent and returns early, so the event is never written for a
	// self-affirming stretch. The edit itself is unaffected: it was applied by the time this runs,
	// and this is a rule about the reputation side-effect, not about the edit.
	// THE DATA IS READ FROM THE ROW, not taken from the model. models.Edit.Data exists and the
	// converter does fill it -- but the rule's own input is the edit's stored jsonb, and this is the
	// one place that decides whether to pay XP, so it reads what the database holds rather than a
	// field that a future converter change, a partially-selected row or a hand-built model could
	// leave empty. An empty payload would read as "no assertion" and pay the farm.
	assertionData, err := s.editDataFor(ctx, edit)
	if err != nil {
		// Unreadable data means the rule cannot be applied. Fail OPEN, for the reason recorded
		// above: a lost trust event is recoverable from the edits table, a silently withheld one is
		// not visible at all, and a curator who did nothing wrong must not lose reputation because a
		// read failed.
		logger.Errorf("could not read edit %s data, so the §7.24.1 XP rule was applied without it: %v", edit.ID, err)
		assertionData = nil
	}

	if editDataCarriesVerifiedUnknown(assertionData) {
		if !assertionEarnsTrustRaw(s.previousEditorOf(ctx, edit), edit.UserID.UUID, assertionData) {
			logger.Infof(
				"no trust for edit %s: its author asserted a verified-unknown on an entity they had just edited (SPEC §7.24.1)",
				edit.ID)
			return
		}
	}

	// The edit id is the dedup entity: an edit is applied at most once, so this
	// key is a genuine exactly-once guard. If a future code path ever applies
	// the same edit twice, the second RecordTrustEvent is a no-op rather than a
	// silent double increment.
	entityID := edit.ID
	if _, err := s.trust.RecordEvent(ctx, trust.Event{
		UserID:     edit.UserID.UUID,
		Kind:       kind,
		Delta:      delta,
		EntityType: "edit",
		EntityID:   &entityID,
	}); err != nil {
		logger.Errorf("Failed to record %s trust event for edit %s: %v", kind, edit.ID, err)
	}
}

// editDataFor returns an edit's stored data payload.
func (s *Edit) editDataFor(ctx context.Context, edit *models.Edit) ([]byte, error) {
	if len(edit.Data) > 0 {
		return edit.Data, nil
	}
	row, err := s.queries.FindEdit(ctx, edit.ID)
	if err != nil {
		return nil, err
	}
	return row.Data, nil
}

// previousEditorOf returns the author of the most recent OTHER edit of the entity this edit targets,
// or uuid.Nil when there is none -- or when the history could not be read.
//
// A READ FAILURE IS TREATED AS "NO PREVIOUS EDITOR", which makes the assertion EARN trust. That
// direction is deliberate and follows this file's own reasoning about the trust event itself: a lost
// trust event is recoverable from the edits table, there is no unapply path, and a rule that starts
// withholding XP from curators because a query failed would look like a bug rather than like a
// farm. The failure is logged so that a rule which stopped being applied is visible.
//
// Scene-shaped because the WRITE PATH is scene-shaped: `verified_unknowns` is on the scene edit
// details input, and no other entity type can carry an assertion yet. The rule is inert rather than
// wrong for those types -- editDataCarriesVerifiedUnknown answers false for their data -- and a
// second entity type means a second join here.
func (s *Edit) previousEditorOf(ctx context.Context, edit *models.Edit) uuid.UUID {
	if edit.TargetType != string(models.TargetTypeEnumScene) {
		return uuid.Nil
	}
	previous, err := s.queries.GetPreviousSceneEditAuthor(ctx, edit.ID)
	if err != nil {
		// errutil.IgnoreNotFound is the house way of saying "no rows is an answer". Anything else
		// is a real read failure and is named, because the rule is silently not applied.
		if err := errutil.IgnoreNotFound(err); err != nil {
			logger.Errorf("could not read the previous editor of edit %s, so the §7.24.1 XP rule was applied without it: %v", edit.ID, err)
		}
		return uuid.Nil
	}
	if !previous.Valid {
		return uuid.Nil
	}
	return previous.UUID
}

func (s *Edit) FindByID(ctx context.Context, id uuid.UUID) (*models.Edit, error) {
	edit, err := s.queries.FindEdit(ctx, id)
	if err != nil {
		return nil, errutil.IgnoreNotFound(err)
	}
	return converter.EditToModelPtr(edit), nil
}

func (s *Edit) GetComments(ctx context.Context, editID uuid.UUID) ([]models.EditComment, error) {
	comments, err := s.queries.GetEditComments(ctx, editID)
	if err != nil {
		return nil, err
	}

	result := converter.EditCommentsToModels(comments)

	// Hidden comments are only visible to moderators and the comment's author
	if err := auth.ValidateRole(ctx, models.RoleEnumModerate); err != nil {
		currentUser := auth.GetCurrentUser(ctx)
		result = slices.DeleteFunc(result, func(c models.EditComment) bool {
			isOwner := currentUser != nil && c.UserID.Valid && c.UserID.UUID == currentUser.ID
			return c.IsHidden && !isOwner
		})
	}

	return result, nil
}

func (s *Edit) GetVotes(ctx context.Context, editID uuid.UUID) ([]models.EditVote, error) {
	votes, err := s.queries.GetEditVotes(ctx, editID)
	if err != nil {
		return nil, err
	}
	return converter.EditVotesToModels(votes), nil
}

// LoadVotesByEditIDs returns votes grouped in the same order as the supplied edit IDs.
func (s *Edit) LoadVotesByEditIDs(ctx context.Context, ids []uuid.UUID) ([][]models.EditVote, []error) {
	return loadutil.Many(ids,
		func(ids []uuid.UUID) ([]queries.EditVote, error) { return s.queries.GetEditVotesByEditIDs(ctx, ids) },
		func(vote queries.EditVote) uuid.UUID { return vote.EditID },
		converter.EditVoteToModel,
	)
}

func (s *Edit) Delete(ctx context.Context, id uuid.UUID) (bool, error) {
	err := s.queries.DeleteEdit(ctx, id)
	if err != nil {
		return false, err
	}
	return true, nil
}

// DeleteWithAudit deletes a closed edit and creates an audit record
func (s *Edit) DeleteWithAudit(ctx context.Context, input models.DeleteEditInput) error {
	currentUser := auth.GetCurrentUser(ctx)
	if currentUser == nil {
		return fmt.Errorf("no authenticated user found")
	}

	return s.withTxn(func(tx *queries.Queries) error {
		// Fetch the edit to verify it exists and is closed
		dbEdit, err := tx.FindEdit(ctx, input.ID)
		if err != nil {
			return fmt.Errorf("failed to find edit: %w", err)
		}

		// Verify edit is closed
		if dbEdit.ClosedAt == nil {
			return ErrPendingEdit
		}

		// Only create audit log if retention is enabled (> 0 days)
		retentionDays := config.GetModAuditRetentionDays()
		if retentionDays > 0 {
			auditData := struct {
				queries.Edit
				Data      json.RawMessage `json:"data"`
				DeletedBy uuid.UUID       `json:"deleted_by"`
				DeletedAt time.Time       `json:"deleted_at"`
			}{
				Edit:      dbEdit,
				Data:      dbEdit.Data,
				DeletedBy: currentUser.ID,
				DeletedAt: time.Now(),
			}

			// Marshal audit data to JSON
			auditDataJSON, err := json.Marshal(auditData)
			if err != nil {
				return fmt.Errorf("failed to marshal audit data: %w", err)
			}

			// Create mod_audit record
			auditID, err := uuid.NewV7()
			if err != nil {
				return fmt.Errorf("failed to generate audit ID: %w", err)
			}

			_, err = tx.CreateModAudit(ctx, queries.CreateModAuditParams{
				ID:         auditID,
				Action:     queries.ModAuditActionEDITDELETE,
				UserID:     uuid.NullUUID{UUID: currentUser.ID, Valid: true},
				TargetID:   dbEdit.ID,
				TargetType: "EDIT",
				Data:       auditDataJSON,
				Reason:     &input.Reason,
			})
			if err != nil {
				return fmt.Errorf("failed to create audit record: %w", err)
			}
		}

		if err := tx.DeleteNotificationsByEditComments(ctx, input.ID); err != nil {
			return fmt.Errorf("failed to delete comment notifications for edit: %w", err)
		}

		if err := tx.DeleteNotificationsByTargetID(ctx, input.ID); err != nil {
			return fmt.Errorf("failed to delete notifications for edit: %w", err)
		}

		// Delete the edit (cascades to comments and votes)
		if err := tx.DeleteEdit(ctx, input.ID); err != nil {
			return fmt.Errorf("failed to delete edit: %w", err)
		}

		return nil
	})
}

// AmendEdit amends a closed edit by removing specified fields/items from the edit data
func (s *Edit) AmendEdit(ctx context.Context, input models.AmendEditInput) (*models.Edit, error) {
	currentUser := auth.GetCurrentUser(ctx)
	if currentUser == nil {
		return nil, fmt.Errorf("no authenticated user found")
	}

	if len(input.RemoveFields) == 0 && len(input.RemoveAddedItems) == 0 && len(input.RemoveRemovedItems) == 0 {
		return nil, ErrNoChangesToAmend
	}

	var updatedEdit *models.Edit
	err := s.withTxn(func(tx *queries.Queries) error {
		dbEdit, err := tx.FindEdit(ctx, input.ID)
		if err != nil {
			return fmt.Errorf("failed to find edit: %w", err)
		}

		if dbEdit.ClosedAt == nil {
			return ErrAmendPendingEdit
		}

		var editData map[string]any
		if err := json.Unmarshal(dbEdit.Data, &editData); err != nil {
			return fmt.Errorf("failed to parse edit data: %w", err)
		}

		newData, _ := editData["new_data"].(map[string]any)
		oldData, _ := editData["old_data"].(map[string]any)
		removedData := make(map[string]any)

		// Remove scalar fields
		for _, field := range input.RemoveFields {
			if val, exists := newData[field]; exists {
				removedData[field] = val
				delete(newData, field)
			}
			delete(oldData, field)
		}

		// Remove array items
		for _, removal := range input.RemoveAddedItems {
			removeArrayItems(newData, "added_"+removal.Field, removal.Indices, removedData)
		}
		for _, removal := range input.RemoveRemovedItems {
			removeArrayItems(newData, "removed_"+removal.Field, removal.Indices, removedData)
		}

		if len(newData) == 0 {
			return ErrAmendEmptyResult
		}

		updatedData, err := json.Marshal(editData)
		if err != nil {
			return fmt.Errorf("failed to marshal updated edit data: %w", err)
		}

		if config.GetModAuditRetentionDays() > 0 {
			if err := s.createAmendAudit(ctx, tx, dbEdit.ID, currentUser.ID, input.Reason, removedData); err != nil {
				return err
			}
		}

		dbEdit, err = tx.UpdateEditData(ctx, queries.UpdateEditDataParams{
			ID:   input.ID,
			Data: updatedData,
		})
		if err != nil {
			return fmt.Errorf("failed to update edit data: %w", err)
		}

		updatedEdit = converter.EditToModelPtr(dbEdit)
		return nil
	})

	return updatedEdit, err
}

func (s *Edit) createAmendAudit(ctx context.Context, tx *queries.Queries, editID, userID uuid.UUID, reason string, removedData map[string]any) error {
	removedDataJSON, err := json.Marshal(removedData)
	if err != nil {
		return fmt.Errorf("failed to marshal removed data: %w", err)
	}

	auditDataJSON, err := json.Marshal(models.EditAmendmentAuditData{
		EditID:      editID,
		AmendedBy:   userID,
		AmendedAt:   time.Now(),
		RemovedData: removedDataJSON,
	})
	if err != nil {
		return fmt.Errorf("failed to marshal audit data: %w", err)
	}

	auditID, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("failed to generate audit ID: %w", err)
	}

	_, err = tx.CreateModAudit(ctx, queries.CreateModAuditParams{
		ID:         auditID,
		Action:     queries.ModAuditActionEDITAMENDMENT,
		UserID:     uuid.NullUUID{UUID: userID, Valid: true},
		TargetID:   editID,
		TargetType: "EDIT",
		Data:       auditDataJSON,
		Reason:     &reason,
	})
	if err != nil {
		return fmt.Errorf("failed to create audit record: %w", err)
	}
	return nil
}

// UpdateComment lets a moderator replace a comment's text, preserving the
// original in the moderation audit log.
func (s *Edit) UpdateComment(ctx context.Context, input models.UpdateEditCommentInput) (*models.EditComment, error) {
	currentUser := auth.GetCurrentUser(ctx)
	if currentUser == nil {
		return nil, fmt.Errorf("no authenticated user found")
	}

	var updated *models.EditComment
	err := s.withTxn(func(tx *queries.Queries) error {
		comment, err := tx.FindEditComment(ctx, input.ID)
		if err != nil {
			return fmt.Errorf("failed to find comment: %w", err)
		}

		if config.GetModAuditRetentionDays() > 0 {
			auditData, err := json.Marshal(models.EditCommentUpdateAuditData{
				CommentID:    comment.ID,
				EditID:       comment.EditID,
				UpdatedBy:    currentUser.ID,
				UpdatedAt:    time.Now(),
				PreviousText: comment.Text,
			})
			if err != nil {
				return fmt.Errorf("failed to marshal audit data: %w", err)
			}
			if err := s.createCommentAudit(ctx, tx, queries.ModAuditActionEDITCOMMENTUPDATE, comment.ID, currentUser.ID, input.Reason, auditData); err != nil {
				return err
			}
		}

		dbComment, err := tx.UpdateEditCommentText(ctx, queries.UpdateEditCommentTextParams{
			ID:   input.ID,
			Text: input.Comment,
		})
		if err != nil {
			return fmt.Errorf("failed to update comment: %w", err)
		}

		updated = converter.EditCommentToModelPtr(dbComment)
		return nil
	})

	return updated, err
}

// HideComment lets a moderator hide or unhide a comment from public view.
func (s *Edit) HideComment(ctx context.Context, input models.HideEditCommentInput) (*models.EditComment, error) {
	currentUser := auth.GetCurrentUser(ctx)
	if currentUser == nil {
		return nil, fmt.Errorf("no authenticated user found")
	}

	var updated *models.EditComment
	err := s.withTxn(func(tx *queries.Queries) error {
		comment, err := tx.FindEditComment(ctx, input.ID)
		if err != nil {
			return fmt.Errorf("failed to find comment: %w", err)
		}

		// The primary (submission) comment holds the edit's description and can't be hidden
		primaryID, err := tx.GetPrimaryEditCommentID(ctx, comment.EditID)
		if err != nil {
			return fmt.Errorf("failed to find primary comment: %w", err)
		}
		if primaryID == comment.ID {
			return ErrHidePrimaryComment
		}

		if config.GetModAuditRetentionDays() > 0 {
			auditData, err := json.Marshal(models.EditCommentHideAuditData{
				CommentID: comment.ID,
				EditID:    comment.EditID,
				ChangedBy: currentUser.ID,
				ChangedAt: time.Now(),
				Hidden:    input.Hidden,
			})
			if err != nil {
				return fmt.Errorf("failed to marshal audit data: %w", err)
			}
			if err := s.createCommentAudit(ctx, tx, queries.ModAuditActionEDITCOMMENTHIDE, comment.ID, currentUser.ID, input.Reason, auditData); err != nil {
				return err
			}
		}

		dbComment, err := tx.SetEditCommentHidden(ctx, queries.SetEditCommentHiddenParams{
			ID:       input.ID,
			IsHidden: input.Hidden,
		})
		if err != nil {
			return fmt.Errorf("failed to update comment: %w", err)
		}

		updated = converter.EditCommentToModelPtr(dbComment)
		return nil
	})

	return updated, err
}

func (s *Edit) createCommentAudit(ctx context.Context, tx *queries.Queries, action queries.ModAuditAction, commentID, userID uuid.UUID, reason *string, auditData []byte) error {
	auditID, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("failed to generate audit ID: %w", err)
	}

	_, err = tx.CreateModAudit(ctx, queries.CreateModAuditParams{
		ID:         auditID,
		Action:     action,
		UserID:     uuid.NullUUID{UUID: userID, Valid: true},
		TargetID:   commentID,
		TargetType: "EDIT_COMMENT",
		Data:       auditData,
		Reason:     reason,
	})
	if err != nil {
		return fmt.Errorf("failed to create audit record: %w", err)
	}
	return nil
}

func removeArrayItems(data map[string]any, field string, indices []int, removed map[string]any) {
	arr, ok := data[field].([]any)
	if !ok {
		return
	}

	// Collect removed items
	var removedItems []any
	for _, idx := range indices {
		if idx >= 0 && idx < len(arr) {
			removedItems = append(removedItems, arr[idx])
		}
	}
	if len(removedItems) > 0 {
		removed[field] = removedItems
	}

	// Sort descending and remove
	slices.SortFunc(indices, func(a, b int) int { return b - a })
	for _, idx := range indices {
		if idx >= 0 && idx < len(arr) {
			arr = slices.Delete(arr, idx, idx+1)
		}
	}

	if len(arr) == 0 {
		delete(data, field)
	} else {
		data[field] = arr
	}
}

func (s *Edit) GetEditTarget(ctx context.Context, id uuid.UUID) (models.EditTarget, error) {
	res, err := s.queries.GetEditTargetID(ctx, id)
	if err != nil {
		return nil, err
	}

	if res.ID.IsNil() {
		return nil, fmt.Errorf("target id not found")
	}

	switch res.TargetType {
	case models.TargetTypeEnumTag.String():
		tag, err := s.queries.FindTag(ctx, res.ID)
		if err != nil {
			return nil, err
		}
		return converter.TagToModelPtr(tag), nil
	case models.TargetTypeEnumContentItem.String():
		item, err := s.queries.GetContentItem(ctx, res.ID)
		if err != nil {
			return nil, err
		}
		return converter.ContentItemToModelPtr(item), nil
	case models.TargetTypeEnumPerformer.String():
		performer, err := s.queries.FindPerformer(ctx, res.ID)
		if err != nil {
			return nil, err
		}
		return converter.PerformerToModelPtr(performer), nil
	case models.TargetTypeEnumStudio.String():
		studio, err := s.queries.FindStudio(ctx, res.ID)
		if err != nil {
			return nil, err
		}
		return converter.StudioToModelPtr(studio), nil
	case models.TargetTypeEnumScene.String():
		scene, err := s.queries.FindScene(ctx, res.ID)
		if err != nil {
			return nil, err
		}
		return converter.SceneToModelPtr(scene), nil
	default:
		return nil, errors.New("not implemented")
	}
}

func (s *Edit) GetMergeSources(ctx context.Context, mergeIDs []uuid.UUID, targetType string) ([]models.EditTarget, error) {
	mergeSources := []models.EditTarget{}
	switch targetType {
	case models.TargetTypeEnumTag.String():
		tags, err := s.queries.FindTagsByIds(ctx, mergeIDs)
		if err != nil {
			return nil, err
		}
		for _, tag := range tags {
			mergeSources = append(mergeSources, converter.TagToModelPtr(tag))
		}
	case models.TargetTypeEnumPerformer.String():
		performers, err := s.queries.FindPerformersByIds(ctx, mergeIDs)
		if err != nil {
			return nil, err
		}
		for _, performer := range performers {
			mergeSources = append(mergeSources, converter.PerformerToModelPtr(performer))
		}
	case models.TargetTypeEnumStudio.String():
		studios, err := s.queries.GetStudios(ctx, mergeIDs)
		if err != nil {
			return nil, err
		}
		for _, studio := range studios {
			mergeSources = append(mergeSources, converter.StudioToModelPtr(studio))
		}
	case models.TargetTypeEnumScene.String():
		scenes, err := s.queries.GetScenes(ctx, mergeIDs)
		if err != nil {
			return nil, err
		}
		for _, scene := range scenes {
			mergeSources = append(mergeSources, converter.SceneToModelPtr(scene))
		}
	default:
		return nil, errors.New("not implemented")
	}

	return mergeSources, nil
}

func (s *Edit) GetMergedURLs(ctx context.Context, id uuid.UUID) ([]models.URL, error) {
	res, err := s.queries.GetMergedURLsForEdit(ctx, id)
	if err != nil {
		return nil, err
	}

	var urls []models.URL
	for _, url := range res {
		u := models.URL{URL: url.Url, SiteID: url.SiteID}
		urls = append(urls, u)
	}
	return urls, nil
}

func (s *Edit) GetMergedImages(ctx context.Context, id uuid.UUID) ([]models.Image, error) {
	res, err := s.queries.GetImagesForEdit(ctx, id)
	if err != nil {
		return nil, err
	}

	return converter.ImagesToModels(res), nil
}

func (s *Edit) GetMergedPerformerAliases(ctx context.Context, id uuid.UUID) ([]string, error) {
	return s.queries.GetEditPerformerAliases(ctx, id)
}

func (s *Edit) GetMergedStudioAliases(ctx context.Context, id uuid.UUID) ([]string, error) {
	return s.queries.GetMergedStudioAliasesForEdit(ctx, id)
}

func (s *Edit) GetMergedPerformerTattoos(ctx context.Context, id uuid.UUID) ([]models.BodyModification, error) {
	res, err := s.queries.GetEditPerformerTattoos(ctx, id)
	if err != nil {
		return nil, err
	}

	var mods []models.BodyModification
	for _, mod := range res {
		location := ""
		if mod.Location != nil {
			location = *mod.Location
		}
		bodyMod := models.BodyModification{
			Location:    location,
			Description: mod.Description,
		}
		mods = append(mods, bodyMod)
	}
	return mods, err
}

func (s *Edit) GetMergedPerformerPiercings(ctx context.Context, id uuid.UUID) ([]models.BodyModification, error) {
	res, err := s.queries.GetEditPerformerPiercings(ctx, id)
	if err != nil {
		return nil, err
	}

	var mods []models.BodyModification
	for _, mod := range res {
		location := ""
		if mod.Location != nil {
			location = *mod.Location
		}
		bodyMod := models.BodyModification{
			Location:    location,
			Description: mod.Description,
		}
		mods = append(mods, bodyMod)
	}
	return mods, err
}

func (s *Edit) GetMergedTags(ctx context.Context, id uuid.UUID) ([]models.Tag, error) {
	tags, err := s.queries.GetMergedTagsForEdit(ctx, id)
	if err != nil {
		return nil, err
	}
	return converter.TagsToModels(tags), nil
}

func (s *Edit) GetMergedPerformers(ctx context.Context, id uuid.UUID) ([]models.PerformerAppearance, error) {
	performers, err := s.queries.GetMergedPerformersForEdit(ctx, id)
	if err != nil {
		return nil, err
	}

	var result []models.PerformerAppearance
	for _, performer := range performers {
		convertedPerformer := converter.PerformerToModelPtr(performer.Performer)

		result = append(result, models.PerformerAppearance{
			Performer: convertedPerformer,
			As:        performer.As,
		})
	}
	return result, nil
}

func (s *Edit) FindByPerformerID(ctx context.Context, performerID uuid.UUID) ([]models.Edit, error) {
	edits, err := s.queries.GetEditsByPerformer(ctx, performerID)
	if err != nil {
		return nil, err
	}

	var modelEdits []models.Edit
	for _, edit := range edits {
		modelEdits = append(modelEdits, converter.EditToModel(edit))
	}

	return modelEdits, nil
}

func (s *Edit) FindByStudioID(ctx context.Context, studioID uuid.UUID) ([]models.Edit, error) {
	edits, err := s.queries.GetEditsByStudio(ctx, studioID)
	if err != nil {
		return nil, err
	}

	var modelEdits []models.Edit
	for _, edit := range edits {
		modelEdits = append(modelEdits, converter.EditToModel(edit))
	}

	return modelEdits, nil
}

func (s *Edit) FindByTagID(ctx context.Context, tagID uuid.UUID) ([]models.Edit, error) {
	edits, err := s.queries.GetEditsByTag(ctx, tagID)
	if err != nil {
		return nil, err
	}

	var modelEdits []models.Edit
	for _, edit := range edits {
		modelEdits = append(modelEdits, converter.EditToModel(edit))
	}

	return modelEdits, nil
}

// Dataloader for edits for multiple scenes
func (s *Edit) LoadEditsBySceneIds(ctx context.Context, ids []uuid.UUID) ([][]models.Edit, []error) {
	// The query sorts globally, so each group stays in created_at DESC order.
	return loadutil.Many(ids,
		func(ids []uuid.UUID) ([]queries.GetEditsBySceneIdsRow, error) {
			return s.queries.GetEditsBySceneIds(ctx, ids)
		},
		func(row queries.GetEditsBySceneIdsRow) uuid.UUID { return row.SceneID },
		func(row queries.GetEditsBySceneIdsRow) models.Edit { return converter.EditToModel(row.Edit) },
	)

}

func (s *Edit) CreateSceneEdit(ctx context.Context, input models.SceneEditInput) (*models.Edit, error) {
	UUID, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}

	currentUser := auth.GetCurrentUser(ctx)
	if err := validateBotEdit(ctx, input.Edit); err != nil {
		return nil, err
	}

	newEdit := models.NewEdit(UUID, currentUser.ID, models.TargetTypeEnumScene, input.Edit)

	// For scene create, check if draft exist if draft is required
	if config.GetRequireSceneDraft() && input.Edit.Operation == models.OperationEnumCreate {
		if input.Details != nil && input.Details.DraftID != nil {
			_, err := s.queries.FindDraft(ctx, *input.Details.DraftID)
			if err != nil {
				return nil, ErrSceneDraftRequired
			}
		} else {
			return nil, ErrSceneDraftRequired
		}
	}

	err = s.withTxn(func(tx *queries.Queries) error {
		p := Scene(ctx, tx, newEdit)
		inputArgs := utils.Arguments(ctx).Field("input")
		if err := p.Edit(input, inputArgs, false); err != nil {
			return err
		}

		newEdit, err = p.CreateEdit()
		if err != nil {
			return err
		}

		if err := p.CreateJoin(input); err != nil {
			return err
		}

		if input.Details != nil && input.Details.DraftID != nil {
			if err := destroySubmittedDraft(ctx, tx, *input.Details.DraftID, currentUser.ID); err != nil {
				return err
			}
		}

		return p.CreateComment(currentUser.ID, input.Edit.Comment)
	})

	return newEdit, err
}

func (s *Edit) UpdateSceneEdit(ctx context.Context, id uuid.UUID, input models.SceneEditInput) (*models.Edit, error) {
	currentUser := auth.GetCurrentUser(ctx)

	var edit *models.Edit
	err := s.withTxn(func(tx *queries.Queries) error {
		dbEdit, err := tx.FindEdit(ctx, id)
		if err != nil {
			return err
		}

		edit = converter.EditToModelPtr(dbEdit)
		if err = validateEditUpdate(ctx, s, *edit, currentUser.ID); err != nil {
			return err
		}
		if err = validateEditTargetID(edit, input.Edit); err != nil {
			return err
		}

		p := Scene(ctx, tx, edit)
		inputArgs := utils.Arguments(ctx).Field("input")
		if err := p.Edit(input, inputArgs, true); err != nil {
			return err
		}

		edit, err = p.UpdateEdit()
		if err != nil {
			return err
		}

		return p.CreateComment(currentUser.ID, input.Edit.Comment)
	})

	return edit, err
}

func (s *Edit) CreateStudioEdit(ctx context.Context, input models.StudioEditInput) (*models.Edit, error) {
	UUID, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}

	// create the edit
	currentUser := auth.GetCurrentUser(ctx)
	if err := validateBotEdit(ctx, input.Edit); err != nil {
		return nil, err
	}

	newEdit := models.NewEdit(UUID, currentUser.ID, models.TargetTypeEnumStudio, input.Edit)

	err = s.withTxn(func(tx *queries.Queries) error {
		p := Studio(ctx, tx, newEdit)
		inputArgs := utils.Arguments(ctx).Field("input")
		if err := p.Edit(input, inputArgs); err != nil {
			return err
		}

		newEdit, err = p.CreateEdit()
		if err != nil {
			return err
		}

		if err := p.CreateJoin(input); err != nil {
			return err
		}

		return p.CreateComment(currentUser.ID, input.Edit.Comment)
	})

	return newEdit, err
}

func (s *Edit) UpdateStudioEdit(ctx context.Context, id uuid.UUID, input models.StudioEditInput) (*models.Edit, error) {
	currentUser := auth.GetCurrentUser(ctx)

	var edit *models.Edit
	err := s.withTxn(func(tx *queries.Queries) error {
		dbEdit, err := tx.FindEdit(ctx, id)
		if err != nil {
			return err
		}

		edit = converter.EditToModelPtr(dbEdit)
		if err = validateEditUpdate(ctx, s, *edit, currentUser.ID); err != nil {
			return err
		}
		if err = validateEditTargetID(edit, input.Edit); err != nil {
			return err
		}

		p := Studio(ctx, tx, edit)
		inputArgs := utils.Arguments(ctx).Field("input")
		if err := p.Edit(input, inputArgs); err != nil {
			return err
		}

		edit, err = p.UpdateEdit()
		if err != nil {
			return err
		}

		return p.CreateComment(currentUser.ID, input.Edit.Comment)
	})

	return edit, err
}

func (s *Edit) CreateTagEdit(ctx context.Context, input models.TagEditInput) (*models.Edit, error) {
	if config.GetRequireTagRole() {
		if err := auth.ValidateRole(ctx, models.RoleEnumEditTags); err != nil {
			return nil, err
		}
	}

	UUID, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}

	// create the edit
	currentUser := auth.GetCurrentUser(ctx)
	if err := validateBotEdit(ctx, input.Edit); err != nil {
		return nil, err
	}

	newEdit := models.NewEdit(UUID, currentUser.ID, models.TargetTypeEnumTag, input.Edit)

	err = s.withTxn(func(tx *queries.Queries) error {
		p := Tag(ctx, tx, newEdit)
		inputArgs := utils.Arguments(ctx).Field("input")
		if err := p.Edit(input, inputArgs); err != nil {
			return err
		}

		newEdit, err = p.CreateEdit()
		if err != nil {
			return err
		}

		if err := p.CreateJoin(input); err != nil {
			return err
		}

		return p.CreateComment(currentUser.ID, input.Edit.Comment)
	})

	return newEdit, err
}

func (s *Edit) UpdateTagEdit(ctx context.Context, id uuid.UUID, input models.TagEditInput) (*models.Edit, error) {
	currentUser := auth.GetCurrentUser(ctx)

	var edit *models.Edit
	err := s.withTxn(func(tx *queries.Queries) error {
		dbEdit, err := tx.FindEdit(ctx, id)
		if err != nil {
			return err
		}

		edit = converter.EditToModelPtr(dbEdit)
		if err = validateEditUpdate(ctx, s, *edit, currentUser.ID); err != nil {
			return err
		}
		if err = validateEditTargetID(edit, input.Edit); err != nil {
			return err
		}

		p := Tag(ctx, tx, edit)
		inputArgs := utils.Arguments(ctx).Field("input")
		if err := p.Edit(input, inputArgs); err != nil {
			return err
		}

		edit, err = p.UpdateEdit()
		if err != nil {
			return err
		}

		return p.CreateComment(currentUser.ID, input.Edit.Comment)
	})

	return edit, err
}

func (s *Edit) CreateContentItemEdit(ctx context.Context, input models.ContentItemEditInput) (*models.Edit, error) {
	UUID, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}

	currentUser := auth.GetCurrentUser(ctx)
	if err := validateBotEdit(ctx, input.Edit); err != nil {
		return nil, err
	}

	newEdit := models.NewEdit(UUID, currentUser.ID, models.TargetTypeEnumContentItem, input.Edit)

	err = s.withTxn(func(tx *queries.Queries) error {
		p := ContentItem(ctx, tx, newEdit)
		inputArgs := utils.Arguments(ctx).Field("input")
		if err := p.Edit(input, inputArgs); err != nil {
			return err
		}

		newEdit, err = p.CreateEdit()
		if err != nil {
			return err
		}

		if err := p.CreateJoin(input); err != nil {
			return err
		}

		return p.CreateComment(currentUser.ID, input.Edit.Comment)
	})

	return newEdit, err
}

func (s *Edit) UpdateContentItemEdit(ctx context.Context, id uuid.UUID, input models.ContentItemEditInput) (*models.Edit, error) {
	currentUser := auth.GetCurrentUser(ctx)

	var edit *models.Edit
	err := s.withTxn(func(tx *queries.Queries) error {
		dbEdit, err := tx.FindEdit(ctx, id)
		if err != nil {
			return err
		}

		edit = converter.EditToModelPtr(dbEdit)
		if err = validateEditUpdate(ctx, s, *edit, currentUser.ID); err != nil {
			return err
		}
		if err = validateEditTargetID(edit, input.Edit); err != nil {
			return err
		}

		p := ContentItem(ctx, tx, edit)
		inputArgs := utils.Arguments(ctx).Field("input")
		if err := p.Edit(input, inputArgs); err != nil {
			return err
		}

		edit, err = p.UpdateEdit()
		if err != nil {
			return err
		}

		// Re-linked here as well as at creation: an update may be the first time the edit
		// names its target (a modify submitted without an id, then corrected), and the
		// statement is idempotent, so the common case of an unchanged target is a no-op
		// rather than a unique violation.
		if err := p.CreateJoin(input); err != nil {
			return err
		}

		return p.CreateComment(currentUser.ID, input.Edit.Comment)
	})

	return edit, err
}

func (s *Edit) CreatePerformerEdit(ctx context.Context, input models.PerformerEditInput) (*models.Edit, error) {
	UUID, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}

	// create the edit
	currentUser := auth.GetCurrentUser(ctx)
	if err := validateBotEdit(ctx, input.Edit); err != nil {
		return nil, err
	}

	newEdit := models.NewEdit(UUID, currentUser.ID, models.TargetTypeEnumPerformer, input.Edit)

	err = s.withTxn(func(tx *queries.Queries) error {
		p := Performer(ctx, tx, newEdit)
		inputArgs := utils.Arguments(ctx).Field("input")
		if err := p.Edit(input, inputArgs, false); err != nil {
			return err
		}

		newEdit, err = p.CreateEdit()
		if err != nil {
			return err
		}

		if err := p.CreateJoin(input); err != nil {
			return err
		}

		if input.Details != nil && input.Details.DraftID != nil {
			if err := destroySubmittedDraft(ctx, tx, *input.Details.DraftID, currentUser.ID); err != nil {
				return err
			}
		}

		return p.CreateComment(currentUser.ID, input.Edit.Comment)
	})

	return newEdit, err
}

func (s *Edit) UpdatePerformerEdit(ctx context.Context, id uuid.UUID, input models.PerformerEditInput) (*models.Edit, error) {
	currentUser := auth.GetCurrentUser(ctx)

	var edit *models.Edit
	err := s.withTxn(func(tx *queries.Queries) error {
		dbEdit, err := tx.FindEdit(ctx, id)
		if err != nil {
			return err
		}

		edit = converter.EditToModelPtr(dbEdit)
		if err = validateEditUpdate(ctx, s, *edit, currentUser.ID); err != nil {
			return err
		}
		if err = validateEditTargetID(edit, input.Edit); err != nil {
			return err
		}

		p := Performer(ctx, tx, edit)
		inputArgs := utils.Arguments(ctx).Field("input")
		if err := p.Edit(input, inputArgs, true); err != nil {
			return err
		}

		edit, err = p.UpdateEdit()
		if err != nil {
			return err
		}

		return p.CreateComment(currentUser.ID, input.Edit.Comment)
	})

	return edit, err
}

func (s *Edit) CreateVote(ctx context.Context, input models.EditVoteInput) (*models.Edit, error) {
	currentUser := auth.GetCurrentUser(ctx)
	guestID, guest := auth.GuestID(ctx)
	if currentUser == nil && !guest {
		return nil, auth.ErrUnauthorized
	}
	var voteEdit *models.Edit
	if err := s.withTxn(func(tx *queries.Queries) error {
		var err error
		dbEdit, err := tx.FindEdit(ctx, input.ID)
		if err != nil {
			return err
		}
		voteEdit = converter.EditToModelPtr(dbEdit)

		if voteEdit.Status != models.VoteStatusEnumPending.String() {
			return ErrClosedEdit
		}

		if err := auth.ValidateOwner(ctx, voteEdit.UserID.UUID); err == nil {
			return auth.ErrUnauthorized
		}

		if guest {
			if !gates.IsEnforced("guest_writes") || !access.GuestWritesAllowed() {
				return auth.ErrUnauthorized
			}
			if _, err := tx.GetEditVoteByGuest(ctx, queries.GetEditVoteByGuestParams{
				EditID: voteEdit.ID, GuestID: &guestID,
			}); err == nil {
				return ErrDuplicateGuestVote
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err := tx.CreateGuestEditVote(ctx, queries.CreateGuestEditVoteParams{
				EditID: voteEdit.ID, GuestID: &guestID, Vote: input.Vote.String(),
			}); err != nil {
				return err
			}
		} else {
			if err := tx.CreateEditVote(ctx, queries.CreateEditVoteParams{
				UserID: uuid.NullUUID{UUID: currentUser.ID, Valid: true},
				EditID: voteEdit.ID,
				Vote:   input.Vote.String(),
			}); err != nil {
				return err
			}
		}

		// Re-fetch the edit to get the updated vote_count from the database trigger
		dbEdit, err = tx.FindEdit(ctx, input.ID)
		if err != nil {
			return err
		}
		voteEdit = converter.EditToModelPtr(dbEdit)

		return nil
	}); err != nil {
		return nil, err
	}

	result, err := s.resolveEditStatus(ctx, voteEdit)
	// nolint: exhaustive
	switch result {
	case models.VoteStatusEnumAccepted:
		updatedEdit, applyErr := s.ApplyEdit(ctx, input.ID, false)
		if applyErr != nil {
			return nil, applyErr
		}
		return updatedEdit, nil
	case models.VoteStatusEnumRejected:
		updatedEdit, closeErr := s.CloseEdit(ctx, input.ID, models.VoteStatusEnumRejected)
		if closeErr != nil {
			return nil, closeErr
		}
		return updatedEdit, nil
	}

	return voteEdit, err
}

func (s *Edit) CreateComment(ctx context.Context, input models.EditCommentInput) (*models.Edit, *models.EditComment, error) {
	edit, err := s.queries.FindEdit(ctx, input.ID)
	if err != nil {
		return nil, nil, err
	}

	// THE VOCABULARY IS CHECKED BEFORE THE WRITE, and before the transaction opens: a comment of a
	// kind nobody declared, or one carrying a structured field its kind has no room for, is refused
	// with a name rather than stored and refused later by the database's CHECK as a constraint
	// violation. The CHECK is still the guarantee; this is the message.
	kind := KindOf(kindString(input.Kind))
	var performer uuid.NullUUID
	if input.PerformerID != nil {
		performer = uuid.NullUUID{UUID: *input.PerformerID, Valid: true}
	}
	if err := ValidateKind(kind, performerIDOrNil(performer)); err != nil {
		return nil, nil, err
	}

	var comment *models.EditComment
	err = s.withTxn(func(tx *queries.Queries) error {
		currentUser := auth.GetCurrentUser(ctx)
		text, err := linkCommentEntities(ctx, tx, input.Comment)
		if err != nil {
			return err
		}
		params, err := converter.CreateEditCommentParams(edit.ID, currentUser.ID, text, string(kind), performer)
		if err != nil {
			return err
		}
		dbComment, err := tx.CreateEditComment(ctx, params)
		if err != nil {
			return err
		}
		comment = converter.EditCommentToModelPtr(dbComment)
		return nil
	})

	return converter.EditToModelPtr(edit), comment, err
}

func (s *Edit) Cancel(ctx context.Context, input models.CancelEditInput) (*models.Edit, error) {
	e, err := s.queries.FindEdit(ctx, input.ID)
	if err != nil {
		return nil, err
	}

	if err = auth.ValidateOwner(ctx, e.UserID.UUID); err == nil {
		return s.CloseEdit(ctx, input.ID, models.VoteStatusEnumCanceled)
	} else if err = auth.ValidateRole(ctx, models.RoleEnumModerate); err == nil {
		currentUser := auth.GetCurrentUser(ctx)

		if err := s.queries.CreateEditVote(ctx, queries.CreateEditVoteParams{
			UserID: uuid.NullUUID{UUID: currentUser.ID, Valid: true},
			EditID: e.ID,
			Vote:   models.VoteTypeEnumImmediateReject.String(),
		}); err != nil {
			return nil, err
		}

		return s.CloseEdit(ctx, input.ID, models.VoteStatusEnumImmediateRejected)
	}

	return nil, err
}

func (s *Edit) Apply(ctx context.Context, input models.ApproveEditInput) (*models.Edit, error) {
	edit, err := s.queries.FindEdit(ctx, input.ID)
	if err != nil {
		return nil, err
	}

	currentUser := auth.GetCurrentUser(ctx)

	if err := s.queries.CreateEditVote(ctx, queries.CreateEditVoteParams{
		UserID: uuid.NullUUID{UUID: currentUser.ID, Valid: true},
		EditID: edit.ID,
		Vote:   models.VoteTypeEnumImmediateAccept.String(),
	}); err != nil {
		return nil, err
	}

	return s.ApplyEdit(ctx, input.ID, true)
}

func validateBotEdit(ctx context.Context, input *models.EditInput) error {
	if input.Bot != nil && *input.Bot {
		if err := auth.ValidateBot(ctx); err != nil {
			return ErrUnauthorizedBot
		}
	}

	return nil
}

// mayUpdateEdit reports whether thisUser may update an edit owned by ownerID.
//
// THREE ROLES PASS, checked in this order. The order is about COST, not about
// privilege: ownership is a field comparison, admin is a context read, and the
// trust threshold is a database round trip. Cheapest first means the common case
// -- the creator updating their own edit -- costs nothing beyond the edit fetch
// that already happened, and the one database lookup is only paid for a
// non-owner who is not an admin.
//
//  1. THE OWNER. Always. This is pre-#708 behaviour and is unconditional.
//  2. ADMIN. Upstream PR #708's case. A role check, NOT a trust level -- an
//     admin with no trust rollup reads as LevelPublic, so folding admin into the
//     trust comparison would deny the very case #708 exists to permit.
//  3. THE CONFIGURABLE TRUST THRESHOLD. An operator policy knob, generalising
//     #708 from "admins" to "anyone at or above this level".
//
// The threshold is read from config rather than passed in so that the four
// call sites cannot disagree about it, and so that changing it does not require
// touching four places.
func mayUpdateEdit(ctx context.Context, s *Edit, edit models.Edit, userID uuid.UUID) (bool, error) {
	if edit.UserID.UUID == userID {
		return true, nil
	}

	// Admin before the trust lookup: a role check is a context read, while the
	// trust check is a database round trip. Putting it here means an admin
	// update never touches user_trust at all -- which matters because an admin
	// account is the case most likely to have no trust rollup at all.
	if auth.IsRole(ctx, models.RoleEnumAdmin) {
		return true, nil
	}

	minLevel := config.GetEditUpdateMinTrustLevel()
	if minLevel < 0 {
		return false, nil
	}

	level, err := s.trust.Level(ctx, userID)
	if err != nil {
		// Fail CLOSED. "I could not tell the caller's level" must not read as
		// "probably trusted" -- this is the same rule webhook.isPublicIP states
		// about a nil address, and it is the rule whose violation produces an
		// authorisation bug that is found by an incident rather than a test.
		return false, err
	}

	return allowUpdateEdit(false, minLevel, level), nil
}

// allowUpdateEdit is the PURE decision, split out of mayUpdateEdit so the rule
// can be enumerated as a table instead of needing a context, a role and a trust
// row for each case. Same shape as askableFields.
//
// The isAdmin parameter is passed even though mayUpdateEdit already returns
// before reaching it: a rule that cannot express admin is a rule that invites
// someone to call it directly and quietly drop the admin case, so the parameter
// exists and its behaviour is pinned by TestAdminBypassesTheThresholdSeparately.
func allowUpdateEdit(isAdmin bool, minLevel int, level trust.LevelEnum) bool {
	if isAdmin {
		return true
	}
	clamped := config.ClampEditUpdateMinTrustLevel(minLevel)
	if clamped < 0 {
		return false
	}
	return int(level) >= clamped
}

// validateClosedAndLimit holds the two rules that were in validateEditUpdate
// before authority was widened, split out so they can be tested on their own.
//
// They are separate from the authority check because they are ORTHOGONAL to it:
// an admin passing the authority check does not make a closed edit editable or
// excuse the update limit. Folding them together is what would let a refactor
// drop them without a single test going red.
func validateClosedAndLimit(edit models.Edit) error {
	if edit.ClosedAt != nil {
		return ErrUpdateClosedEdit
	}

	if edit.UpdateCount >= config.GetEditUpdateLimit() {
		return ErrUpdateLimit
	}

	return nil
}

func validateEditUpdate(ctx context.Context, s *Edit, edit models.Edit, userID uuid.UUID) error {
	ok, err := mayUpdateEdit(ctx, s, edit, userID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrUnauthorizedUpdate
	}

	return validateClosedAndLimit(edit)
}

func (s *Edit) ApplyEdit(ctx context.Context, editID uuid.UUID, immediate bool) (*models.Edit, error) {
	var updatedEdit *models.Edit
	dbEdit, err := s.queries.FindEdit(ctx, editID)
	if err != nil {
		return nil, err
	}

	edit := converter.EditToModelPtr(dbEdit)
	if err := validateEditPresence(edit); err != nil {
		return nil, err
	}
	if err := validateEditPrerequisites(edit); err != nil {
		edit.Fail()
		return nil, err
	}

	var operation models.OperationEnum
	utils.ResolveEnumString(edit.Operation, &operation)
	var targetType models.TargetTypeEnum
	utils.ResolveEnumString(edit.TargetType, &targetType)

	err = s.withTxn(func(tx *queries.Queries) error {
		var applyer editApplyer
		switch targetType {
		case models.TargetTypeEnumTag:
			applyer = Tag(ctx, tx, edit)
		case models.TargetTypeEnumPerformer:
			applyer = Performer(ctx, tx, edit)
		case models.TargetTypeEnumStudio:
			applyer = Studio(ctx, tx, edit)
		case models.TargetTypeEnumScene:
			applyer = Scene(ctx, tx, edit)
		case models.TargetTypeEnumContentItem:
			applyer = ContentItem(ctx, tx, edit)
		default:
			// A target type with no applier used to fall through this switch and then be
			// dereferenced, so an edit of an unimplemented type panicked the vote sweep --
			// taking down whatever else that sweep was doing. Refused by name instead; a
			// PENDING edit of a type this build cannot apply is a data problem, not a crash.
			return fmt.Errorf("no applier for target type %q", edit.TargetType)
		}

		return applyer.apply()
	})

	success := true
	if err != nil {
		// Failed apply, so we create a comment with error details
		success = false
		commentID, _ := uuid.NewV7()
		text := "###### Edit application failed: ######\n"
		if prereqErr := (*validator.ErrEditPrerequisiteFailed)(nil); errors.As(err, &prereqErr) {
			text = fmt.Sprintf("%sPrerequisite failed: %v", text, err)
		} else {
			text = fmt.Sprintf("%sUnknown Error: %v", text, err)
		}
		modBotID := getModBot(ctx, s.queries)

		comment := models.NewEditComment(commentID, modBotID, edit, text)
		_, err = s.queries.CreateEditComment(ctx, converter.EditCommentToCreateParams(*comment))
		if err != nil {
			return nil, err
		}
	}

	switch {
	case !success:
		edit.Fail()
	case immediate:
		edit.ImmediateAccept()
	default:
		edit.Accept()
	}
	dbEdit, err = s.queries.UpdateEdit(ctx, converter.EditToUpdateParams(*edit))
	if err != nil {
		return nil, err
	}
	updatedEdit = converter.EditToModelPtr(dbEdit)

	// Promote the edit author to vote rights once they cross the threshold.
	//
	// This used to run in a bare `go func()`. Two problems, both recorded in
	// docs/SPEC.md §8.1 and fixed here:
	//
	//  1. The goroutine outlived the request. A test that applied an edit and
	//     then asserted on the author's roles raced the goroutine, so the
	//     assertion was flaky rather than deterministic.
	//  2. It escaped every cancellation path. `ctx` here is the request
	//     context, already cancelled by the time the function returns, so the
	//     only way to give it a lifetime at all is to detach it deliberately --
	//     and a detached goroutine that writes to the database is exactly the
	//     shape that turns one slow query into a pool exhaustion under load.
	//
	// PromoteUserVoteRights is two cheap indexed reads plus one insert, and it
	// already returns its own error. The "TODO: Maybe use cron instead" remains
	// correct for the general case -- if this ever becomes expensive, move it
	// to a real job queue rather than back to a naked goroutine.
	if success {
		// The applied edit is the highest-value trust signal there is (SPEC section
		// 6), and this is the single funnel every accept reaches: an immediate
		// moderator accept (Apply), a vote that tips the tally (CreateVote), and
		// the cron sweep closing an expired edit (CloseCompleted) all call
		// ApplyEdit.
		s.recordTrustEvent(ctx, updatedEdit, trust.KindEditApproved, 1)

		userPromotionThreshold := config.GetVotePromotionThreshold()
		if userPromotionThreshold != nil && updatedEdit.UserID.Valid {
			if err := s.PromoteUserVoteRights(ctx, updatedEdit.UserID.UUID, *userPromotionThreshold); err != nil {
				logger.Errorf("Failed to promote user vote rights: %v", err)
			}
		}
	}

	return updatedEdit, err
}

func (s *Edit) CloseEdit(ctx context.Context, editID uuid.UUID, status models.VoteStatusEnum) (*models.Edit, error) {
	var updatedEdit *models.Edit
	err := s.withTxn(func(tx *queries.Queries) error {
		dbEdit, err := tx.FindEdit(ctx, editID)
		if err != nil {
			return err
		}

		edit := converter.EditToModelPtr(dbEdit)
		if err := validateEditPresence(edit); err != nil {
			return err
		}
		if err := validateEditPrerequisites(edit); err != nil {
			edit.Fail()
			return err
		}

		switch status {
		case models.VoteStatusEnumImmediateRejected:
			edit.ImmediateReject()
		case models.VoteStatusEnumRejected:
			edit.Reject()
		case models.VoteStatusEnumCanceled:
			edit.Cancel()
		default:
			return fmt.Errorf("tried to close with invalid status: %s", status)
		}

		dbEdit, err = tx.UpdateEdit(ctx, converter.EditToUpdateParams(*edit))
		updatedEdit = converter.EditToModelPtr(dbEdit)

		return err
	})

	// After the transaction commits, for the same reason the accept side records
	// outside its transaction: a trust write that is rolled back with the edit
	// would be correct, but a trust write that fails after the edit is committed
	// cannot take the edit back with it.
	if updatedEdit != nil {
		// Only an actual rejection. CloseEdit also handles IMMEDIATE_REJECTED
		// and CANCELED, and a naive recording here charges trust for the author
		// withdrawing their own edit -- which is exactly what the test
		// TestCanceledEditEmitsNoTrustEvent caught. CANCELED is the author
		// changing their mind, a decision the system supports.
		//
		// An immediate reject DOES count: that is a moderator acting on the edit,
		// not the author retracting it.
		if updatedEdit.Status == models.VoteStatusEnumRejected.String() ||
			updatedEdit.Status == models.VoteStatusEnumImmediateRejected.String() {
			s.recordTrustEvent(ctx, updatedEdit, trust.KindEditRejected, 1)
		}
	}

	return updatedEdit, err
}

type editTally struct {
	Accept            int
	Reject            int
	Destructive       bool
	MinPeriodElapsed  bool
	FullPeriodElapsed bool
}

// Shared by vote casting and the cron sweep so the two can't disagree on what closes an edit.
func decideEdit(tally editTally) models.VoteStatusEnum {
	threshold := config.GetVoteApplicationThreshold()

	// Destructive edits stay open for a minimum period however the votes fall.
	if threshold > 0 && (tally.MinPeriodElapsed || !tally.Destructive) {
		if tally.Accept >= threshold && tally.Reject == 0 {
			return models.VoteStatusEnumAccepted
		}
		if tally.Reject >= threshold && tally.Accept == 0 {
			return models.VoteStatusEnumRejected
		}
	}

	if tally.FullPeriodElapsed {
		if tally.Accept-tally.Reject >= netVoteThreshold(tally.Destructive) {
			return models.VoteStatusEnumAccepted
		}
		return models.VoteStatusEnumRejected
	}

	return models.VoteStatusEnumPending
}

// Require at least +1 votes to pass destructive edits
func netVoteThreshold(destructive bool) int {
	if destructive {
		return 1
	}
	return 0
}

// Passing reports whether the edit closes as accepted on the votes cast so far.
func (s *Edit) Passing(edit *models.Edit) bool {
	return edit.VoteCount >= netVoteThreshold(edit.IsDestructive())
}

func (s *Edit) tallyVotes(ctx context.Context, editID uuid.UUID) (accept int, reject int, err error) {
	votes, err := s.GetVotes(ctx, editID)
	if err != nil {
		return 0, 0, err
	}

	accept, reject = countVotes(votes)
	return accept, reject, nil
}

func countVotes(votes []models.EditVote) (accept int, reject int) {
	for _, vote := range votes {
		// A guest vote is quarantined until registration folds it into a real
		// account. Counting it here would let a cookie minted seconds ago close
		// an edit, which is exactly the trust laundering GS-2 refuses.
		if vote.GuestID != nil {
			continue
		}
		switch vote.Vote {
		case models.VoteTypeEnumAccept.String():
			accept++
		case models.VoteTypeEnumReject.String():
			reject++
		}
	}

	return accept, reject
}

// An amended edit restarts its voting period.
func editOpenedAt(edit *models.Edit) time.Time {
	if edit.UpdatedAt != nil {
		return *edit.UpdatedAt
	}
	return edit.CreatedAt
}

// ExpiryTime is when the edit closes if no further votes are cast.
func (s *Edit) ExpiryTime(edit *models.Edit, votes []models.EditVote) *time.Time {
	duration := config.GetVotingPeriod()

	if edit.IsDestructive() {
		accept, reject := countVotes(votes)

		threshold := config.GetVoteApplicationThreshold()
		unanimous := (accept >= threshold && reject == 0) || (reject >= threshold && accept == 0)
		if threshold > 0 && unanimous {
			duration = config.GetMinDestructiveVotingPeriod()
		}
	}

	expiry := editOpenedAt(edit).Add(time.Second * time.Duration(duration))
	return &expiry
}

func (s *Edit) resolveEditStatus(ctx context.Context, edit *models.Edit) (models.VoteStatusEnum, error) {
	accept, reject, err := s.tallyVotes(ctx, edit.ID)
	if err != nil {
		return models.VoteStatusEnumPending, err
	}

	elapsed := time.Since(editOpenedAt(edit)).Seconds()

	return decideEdit(editTally{
		Accept:            accept,
		Reject:            reject,
		Destructive:       edit.IsDestructive(),
		MinPeriodElapsed:  elapsed > float64(config.GetMinDestructiveVotingPeriod()),
		FullPeriodElapsed: elapsed > float64(config.GetVotingPeriod()),
	}), nil
}

func (s *Edit) FindPendingPerformerCreation(ctx context.Context, input models.QueryExistingPerformerInput) ([]models.Edit, error) {
	dbEdits, err := s.queries.FindPendingPerformerCreation(ctx, queries.FindPendingPerformerCreationParams{
		Name: input.Name,
		Urls: input.Urls,
	})

	var edits []models.Edit
	for _, edit := range dbEdits {
		edits = append(edits, converter.EditToModel(edit))
	}

	return edits, err
}

func (s *Edit) FindPendingSceneCreation(ctx context.Context, input models.QueryExistingSceneInput) ([]models.Edit, error) {
	var studioID uuid.NullUUID
	var hashes []string

	if input.StudioID != nil {
		studioID = uuid.NullUUID{UUID: *input.StudioID, Valid: true}
	}
	for _, fp := range input.Fingerprints {
		hashes = append(hashes, fp.Hash.Hex())
	}

	rows, err := s.queries.FindPendingSceneCreation(ctx, queries.FindPendingSceneCreationParams{
		Title:    input.Title,
		StudioID: studioID,
		Hashes:   hashes,
	})
	return converter.EditsToModels(rows), err
}

func (s *Edit) CloseCompleted(ctx context.Context) ([]*models.Edit, error) {
	rows, err := s.queries.FindCompletedEdits(ctx, queries.FindCompletedEditsParams{
		VotingPeriod:        config.GetVotingPeriod(),
		MinimumVotingPeriod: config.GetMinDestructiveVotingPeriod(),
	})
	if err != nil {
		return nil, err
	}

	var closedEdits []*models.Edit
	var errs []error
	for _, row := range rows {
		e := converter.EditToModel(row.Edit)

		var err error
		var closedEdit *models.Edit
		switch decideEdit(editTally{
			Accept:            int(row.AcceptCount),
			Reject:            int(row.RejectCount),
			Destructive:       e.IsDestructive(),
			MinPeriodElapsed:  row.MinPeriodElapsed,
			FullPeriodElapsed: row.FullPeriodElapsed,
		}) {
		case models.VoteStatusEnumAccepted:
			closedEdit, err = s.ApplyEdit(ctx, e.ID, false)
		case models.VoteStatusEnumRejected:
			closedEdit, err = s.CloseEdit(ctx, e.ID, models.VoteStatusEnumRejected)
		default:
			continue
		}

		// One failure must not block the rest of the queue on every subsequent run.
		if err != nil {
			logger.Errorf("Failed to close edit %s: %v", e.ID, err)
			errs = append(errs, err)
			continue
		}

		closedEdits = append(closedEdits, closedEdit)
	}

	logger.Debugf("Closed %d of %d candidate edits", len(closedEdits), len(rows))
	return closedEdits, errors.Join(errs...)
}

func (s *Edit) PromoteUserVoteRights(ctx context.Context, userID uuid.UUID, threshold int) error {
	user, err := s.queries.FindUser(ctx, userID)
	if err != nil {
		return err
	}

	dbRoles, err := s.queries.GetUserRoles(ctx, userID)
	if err != nil {
		return err
	}
	roles := converter.StringsToRoleEnums(dbRoles)

	hasVote := false
	for _, role := range roles {
		if role == models.RoleEnumReadOnly {
			return nil
		}
		if role.Implies(models.RoleEnumVote) {
			hasVote = true
		}
	}

	if !hasVote {
		editCount, err := s.queries.CountUserEditsByStatus(ctx, uuid.NullUUID{UUID: user.ID, Valid: true})
		if err != nil {
			return err
		}

		accepted := 0
		for _, row := range editCount {
			if row.Status == models.VoteStatusEnumAccepted.String() || row.Status == models.VoteStatusEnumImmediateAccepted.String() {
				accepted += int(row.Count)
			}
		}

		if accepted >= threshold {
			_, err := s.queries.CreateUserRoles(ctx, []queries.CreateUserRolesParams{
				{
					UserID: user.ID,
					Role:   models.RoleEnumVote.String(),
				},
			})
			return err
		}
	}

	return nil
}

// Dataloader methods

func (s *Edit) LoadIds(ctx context.Context, ids []uuid.UUID) ([]*models.Edit, []error) {
	return loadutil.One(ids,
		func(ids []uuid.UUID) ([]queries.Edit, error) { return s.queries.GetEditsByIds(ctx, ids) },
		func(edit queries.Edit) uuid.UUID { return edit.ID },
		converter.EditToModelPtr,
	)
}

func (s *Edit) LoadCommentsByIds(ctx context.Context, ids []uuid.UUID) ([]*models.EditComment, []error) {
	return loadutil.One(ids,
		func(ids []uuid.UUID) ([]queries.EditComment, error) { return s.queries.GetEditCommentsByIds(ctx, ids) },
		func(comment queries.EditComment) uuid.UUID { return comment.ID },
		converter.EditCommentToModelPtr,
	)
}
