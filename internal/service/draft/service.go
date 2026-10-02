package draft

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/gofrs/uuid"
	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/converter"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/errutil"
	"github.com/stashapp/stash-box/pkg/utils"
)

type Draft struct {
	queries *queries.Queries
	withTxn queries.WithTxnFunc
}

func NewDraft(queries *queries.Queries, withTxn queries.WithTxnFunc) *Draft {
	return &Draft{
		queries: queries,
		withTxn: withTxn,
	}
}

// FindPerformers takes a slice of DraftEntity performers and returns SceneDraftPerformer models
// by using FindPerformersWithRedirects to resolve existing performers or keep as DraftEntity
func (s *Draft) FindPerformers(ctx context.Context, draftPerformers []models.DraftEntity) ([]models.SceneDraftPerformer, error) {
	var result = make([]models.SceneDraftPerformer, 0, len(draftPerformers))
	for _, p := range draftPerformers {
		if p.ID != nil {
			dbPerformers, err := s.queries.FindPerformerWithRedirect(ctx, *p.ID)
			if err != nil {
				return nil, err
			}

			if len(dbPerformers) > 0 {
				result = append(result, converter.PerformerToModel(dbPerformers[0]))
				continue
			}
		}
		result = append(result, p)
	}

	return result, nil
}

// FindTags takes a slice of DraftEntity tags and returns SceneDraftTag models
// by using FindTagsWithRedirects to resolve existing tags or keep as DraftEntity
func (s *Draft) FindTags(ctx context.Context, draftTags []models.DraftEntity) ([]models.SceneDraftTag, error) {
	var result = make([]models.SceneDraftTag, 0, len(draftTags))
	for _, t := range draftTags {
		if t.ID != nil {
			dbTags, err := s.queries.FindTagWithRedirect(ctx, *t.ID)
			if err != nil {
				return nil, err
			}

			if len(dbTags) > 0 {
				result = append(result, converter.TagToModel(dbTags[0]))
				continue
			}
		}
		result = append(result, t)
	}

	return result, nil
}

// FindStudio takes a DraftEntity studio and returns SceneDraftStudio model
// by using FindStudioWithRedirect to resolve existing studio or keep as DraftEntity
func (s *Draft) FindStudio(ctx context.Context, draftStudio *models.DraftEntity) (models.SceneDraftStudio, error) {
	if draftStudio == nil {
		return nil, nil
	}

	// If the draft studio has an ID, try to find the actual studio
	if draftStudio.ID != nil {
		studio, err := s.queries.FindStudioWithRedirect(ctx, *draftStudio.ID)
		if err != nil {
			return nil, err
		}

		// Return the converted studio
		convertedStudio := converter.StudioToModel(studio)
		return convertedStudio, nil
	}

	// If no ID, return the draft entity
	return *draftStudio, nil
}

func (s *Draft) SubmitScene(ctx context.Context, input models.SceneDraftInput, imageID *uuid.UUID) (*models.DraftSubmissionStatus, error) {
	UUID, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}

	user := auth.GetCurrentUser(ctx)
	newDraft := queries.CreateDraftParams{
		ID:     UUID,
		UserID: user.ID,
		Type:   models.TargetTypeEnumScene.String(),
	}

	data := converter.SceneDraftInputToSceneDraft(input)
	data.Image = imageID

	err = s.withTxn(func(tx *queries.Queries) error {
		if len(input.Tags) > 0 {
			tags, err := s.resolveTags(ctx, input.Tags)
			if err != nil {
				return err
			}
			data.Tags = tags
		}

		// Temporary code, while we deprecate the URL parameter.
		if input.URL != nil {
			data.URLs = []string{*input.URL}
		}

		json, err := utils.ToJSON(data)
		if err != nil {
			return err
		}
		newDraft.Data = json

		_, err = tx.CreateDraft(ctx, newDraft)
		return err
	})

	status := models.DraftSubmissionStatus{}
	if err == nil {
		status.ID = &newDraft.ID
	}

	return &status, err
}

func (s *Draft) SubmitPerformer(ctx context.Context, input models.PerformerDraftInput, imageID *uuid.UUID) (*models.DraftSubmissionStatus, error) {
	UUID, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}

	user := auth.GetCurrentUser(ctx)
	newDraft := queries.CreateDraftParams{
		ID:     UUID,
		UserID: user.ID,
		Type:   models.TargetTypeEnumPerformer.String(),
	}

	data := models.PerformerDraft{
		ID:              input.ID,
		Name:            input.Name,
		Disambiguation:  input.Disambiguation,
		Aliases:         input.Aliases,
		Gender:          input.Gender,
		Birthdate:       input.Birthdate,
		Deathdate:       input.Deathdate,
		Urls:            input.Urls,
		Ethnicity:       input.Ethnicity,
		Country:         input.Country,
		EyeColor:        input.EyeColor,
		HairColor:       input.HairColor,
		Height:          input.Height,
		Weight:          input.Weight,
		Measurements:    input.Measurements,
		BreastType:      input.BreastType,
		Genitals:        input.Genitals,
		Tattoos:         input.Tattoos,
		Piercings:       input.Piercings,
		CareerStartYear: input.CareerStartYear,
		CareerEndYear:   input.CareerEndYear,
		Image:           imageID,
	}

	err = s.withTxn(func(tx *queries.Queries) error {
		json, err := utils.ToJSON(data)
		if err != nil {
			return err
		}
		newDraft.Data = json

		_, err = tx.CreateDraft(ctx, newDraft)
		return err
	})

	status := models.DraftSubmissionStatus{}
	if err == nil {
		status.ID = &newDraft.ID
	}

	return &status, err
}

func (s *Draft) Destroy(ctx context.Context, user *auth.AuthUser, id uuid.UUID) (bool, error) {
	draft, err := s.queries.FindDraft(ctx, id)
	if err != nil {
		return false, err
	}

	if user == nil || draft.UserID != user.ID {
		return false, fmt.Errorf("unauthorized")
	}

	err = s.queries.DeleteDraft(ctx, id)
	return err == nil, err
}

func (s *Draft) resolveTags(ctx context.Context, tags []models.DraftEntityInput) ([]models.DraftEntity, error) {
	var results []models.DraftEntity
	resultMap := make(map[string]bool)

	for _, tag := range tags {
		res := models.DraftEntity{}

		if tag.ID != nil {
			dbTag, err := s.queries.FindTag(ctx, *tag.ID)
			if err == nil && dbTag.ID == *tag.ID {
				res.Name = dbTag.Name
				res.ID = &dbTag.ID
			}
		} else {
			foundTag, err := s.queries.FindTagByNameOrAlias(ctx, tag.Name)
			if err == nil {
				res.Name = foundTag.Name
				res.ID = &foundTag.ID
			}
		}

		if res.Name == "" {
			res = models.DraftEntity{
				Name: tag.Name,
			}
		}

		if _, exists := resultMap[res.Name]; !exists {
			resultMap[res.Name] = true
			results = append(results, res)
		}
	}

	return results, nil
}

func (s *Draft) FindByUser(ctx context.Context, userID uuid.UUID) ([]models.Draft, error) {
	dbDrafts, err := s.queries.FindDraftsByUser(ctx, userID)
	drafts := make([]models.Draft, 0, len(dbDrafts))
	for _, draft := range dbDrafts {
		drafts = append(drafts, converter.DraftToModel(draft))
	}

	return drafts, err
}

func (s *Draft) FindByID(ctx context.Context, draftID uuid.UUID) (*models.Draft, error) {
	draft, err := s.queries.FindDraft(ctx, draftID)
	if err != nil {
		return nil, errutil.IgnoreNotFound(err)
	}

	return converter.DraftToModelPtr(draft), nil
}

func (s *Draft) DeleteExpired(ctx context.Context) error {
	return s.withTxn(func(tx *queries.Queries) error {
		return tx.DeleteExpiredDrafts(ctx, config.GetDraftTimeLimit())
	})
}

// UpdateSceneDraft rewrites an existing scene draft in place -- the write half of autosave.
//
// Drafts predate this: they were written once and read once, so `SubmitScene` minted a fresh id every
// call and ignored `input.id`. That is correct for a submission and wrong for an autosave, which
// re-sends the same draft every few seconds. Without this, a form left open for an hour leaves a
// dozen near-identical rows and `findDrafts` returns all of them.
//
// THREE THINGS THIS DELIBERATELY DOES NOT DO:
//
//   - It does NOT extend the draft's life, and there is no `updated_at` column to move instead.
//     `created_at` stays put, because `DeleteExpiredDrafts` and `Draft.expires` both key on it.
//     Bumping it on save would mean a repeatedly-saved draft never expires, which is the exact case
//     autosave creates and would quietly disable the retention policy that exists to clean up
//     abandoned drafts. Adding `updated_at` is not an option here: `ALTER TABLE drafts` is the one
//     statement sqlc cannot resolve in this schema, and it blocks `sqlc generate` and so the build.
//     The cost is a missing last-saved timestamp; the benefit is the retention sweep keeps working.
//   - It does NOT report a cross-user attempt as an error. `UpdateDraft` carries `user_id` in its
//     predicate, so a row the caller does not own simply does not match; this falls through to
//     creating a fresh draft. An error would be a usable oracle -- "that id exists but is not yours"
//     enumerates real ids, and autosave would probe for it on a timer.
//   - It does NOT need a transaction. The fallback is a single INSERT and the fast path a single
//     UPDATE, and a draft losing one autosave is recoverable by the next one.
func (s *Draft) UpdateSceneDraft(ctx context.Context, draftID uuid.UUID, input models.SceneDraftInput) (*models.DraftSubmissionStatus, error) {
	user := auth.GetCurrentUser(ctx)
	if user == nil {
		return nil, fmt.Errorf("unauthorized")
	}

	// Resolve the same way SubmitScene does, so an autosave and a submit store the same shape of
	// payload. If these two ever diverged, a client restoring an autosaved draft would get back data
	// the submit path cannot read -- a failure that only shows up in the field, days later.
	data := converter.SceneDraftInputToSceneDraft(input)
	if len(input.Tags) > 0 {
		tags, err := s.resolveTags(ctx, input.Tags)
		if err != nil {
			return nil, err
		}
		data.Tags = tags
	}
	// The URL field is deprecated in favour of `urls`, but a client restoring an old autosave may
	// still send it, and dropping it here would lose a URL the user typed.
	if input.URL != nil {
		data.URLs = []string{*input.URL}
	}

	payload, err := utils.ToJSON(data)
	if err != nil {
		return nil, err
	}

	// The update carries the caller's user id in the WHERE clause, so ownership is enforced by the
	// database rather than trusted from Go. Zero rows here is the normal, non-exceptional path when
	// the id is not the caller's or is simply gone.
	updated, err := s.queries.UpdateDraft(ctx, queries.UpdateDraftParams{
		ID:     draftID,
		UserID: user.ID,
		Data:   payload,
	})
	if err == nil {
		status := models.DraftSubmissionStatus{ID: &updated.ID}
		return &status, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	// The draft is gone, or was never the caller's. Either way the client needs something to keep
	// saving, so create a new one rather than failing a form the user is in the middle of editing.
	newID, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	if _, err := s.queries.CreateDraft(ctx, queries.CreateDraftParams{
		ID:     newID,
		UserID: user.ID,
		Type:   models.TargetTypeEnumScene.String(),
		Data:   payload,
	}); err != nil {
		return nil, err
	}
	return &models.DraftSubmissionStatus{ID: &newID}, nil
}
