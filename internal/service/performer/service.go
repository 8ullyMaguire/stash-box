package performer

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/converter"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/errutil"
	"github.com/stashapp/stash-box/internal/service/loadutil"
)

// Performer handles performer-related operations
type Performer struct {
	queries *queries.Queries
	withTxn queries.WithTxnFunc
}

// NewPerformer creates a new performer service
func NewPerformer(queries *queries.Queries, withTxn queries.WithTxnFunc) *Performer {
	return &Performer{
		queries: queries,
		withTxn: withTxn,
	}
}

// WithTxn executes a function within a transaction
func (s *Performer) WithTxn(fn func(*queries.Queries) error) error {
	return s.withTxn(fn)
}

func (s *Performer) RefreshPopularityAllTime(ctx context.Context) error {
	_, err := s.queries.DB().Exec(ctx, "REFRESH MATERIALIZED VIEW CONCURRENTLY performer_popularity_all_time")
	return err
}

// Queries

func (s *Performer) FindByID(ctx context.Context, id uuid.UUID) (*models.Performer, error) {
	// FindPerformerWithRedirect, not FindPerformer: FindPerformer is
	// `WHERE id = $1` with no deleted filter, so it returns soft-deleted
	// performers and merged sources instead of their survivors (#1007).
	performers, err := s.queries.FindPerformerWithRedirect(ctx, id)
	if err != nil {
		return nil, errutil.IgnoreNotFound(err)
	}
	if len(performers) == 0 {
		return nil, nil
	}
	// The UNION can only match one arm for a given id: a live performer, or the
	// survivor this one was merged into. Never both.
	return converter.PerformerToModelPtr(performers[0]), nil
}

// Changelog returns performers changed since the (since, afterID) keyset cursor,
// including deleted/merged performers, ordered by (updated_at, id) for pagination.
func (s *Performer) Changelog(ctx context.Context, since time.Time, afterID uuid.UUID, limit int32) ([]models.EntityChange, error) {
	rows, err := s.queries.PerformerChangelog(ctx, queries.PerformerChangelogParams{
		Since:   since,
		AfterID: afterID,
		Limit:   limit,
	})
	if err != nil {
		return nil, err
	}

	changes := make([]models.EntityChange, len(rows))
	for i, row := range rows {
		changes[i] = models.EntityChange{
			ID:         row.ID,
			UpdatedAt:  row.UpdatedAt,
			Deleted:    row.Deleted,
			RedirectTo: converter.NullUUIDToPtr(row.RedirectTo),
		}
	}
	return changes, nil
}

func (s *Performer) FindByName(ctx context.Context, name string) (*models.Performer, error) {
	performer, err := s.queries.FindPerformerByName(ctx, strings.ToUpper(name))
	if err != nil {
		return nil, errutil.IgnoreNotFound(err)
	}
	return converter.PerformerToModelPtr(performer), nil
}

func (s *Performer) FindByAlias(ctx context.Context, alias string) (*models.Performer, error) {
	performer, err := s.queries.FindPerformerByAlias(ctx, strings.ToUpper(alias))
	if err != nil {
		return nil, errutil.IgnoreNotFound(err)
	}
	return converter.PerformerToModelPtr(performer), nil
}

// Dataloader for performers
func (s *Performer) LoadIds(ctx context.Context, ids []uuid.UUID) ([]*models.Performer, []error) {
	return loadutil.One(ids,
		func(ids []uuid.UUID) ([]queries.Performer, error) { return s.queries.FindPerformersByIds(ctx, ids) },
		func(performer queries.Performer) uuid.UUID { return performer.ID },
		converter.PerformerToModelPtr,
	)
}

// Dataloader for merge target IDs for performers
func (s *Performer) LoadMergeIDsByPerformerIDs(ctx context.Context, ids []uuid.UUID) ([][]uuid.UUID, []error) {
	return loadutil.Many(ids,
		func(ids []uuid.UUID) ([]queries.FindMergeIDsByPerformerIdsRow, error) {
			return s.queries.FindMergeIDsByPerformerIds(ctx, ids)
		},
		func(merge queries.FindMergeIDsByPerformerIdsRow) uuid.UUID { return merge.PerformerID },
		func(merge queries.FindMergeIDsByPerformerIdsRow) uuid.UUID { return merge.MergeID },
	)

}

// Dataloader for merge source IDs for performers
func (s *Performer) LoadMergeIDsBySourcePerformerIDs(ctx context.Context, ids []uuid.UUID) ([][]uuid.UUID, []error) {
	return loadutil.Many(ids,
		func(ids []uuid.UUID) ([]queries.FindMergeIDsBySourcePerformerIdsRow, error) {
			return s.queries.FindMergeIDsBySourcePerformerIds(ctx, ids)
		},
		func(merge queries.FindMergeIDsBySourcePerformerIdsRow) uuid.UUID { return merge.PerformerID },
		func(merge queries.FindMergeIDsBySourcePerformerIdsRow) uuid.UUID { return merge.MergeID },
	)

}

// Dataloader for aliases for multiple performers
func (s *Performer) LoadAliases(ctx context.Context, ids []uuid.UUID) ([][]string, []error) {
	return loadutil.Many(ids,
		func(ids []uuid.UUID) ([]queries.PerformerAlias, error) {
			return s.queries.FindPerformerAliasesByIds(ctx, ids)
		},
		func(alias queries.PerformerAlias) uuid.UUID { return alias.PerformerID },
		func(alias queries.PerformerAlias) string { return alias.Alias },
	)

}

// Dataloader for tattoos for multiple performers
func (s *Performer) LoadTattoos(ctx context.Context, ids []uuid.UUID) ([][]models.BodyModification, []error) {
	return loadutil.Many(ids,
		func(ids []uuid.UUID) ([]queries.PerformerTattoo, error) {
			return s.queries.FindPerformerTattoosByIds(ctx, ids)
		},
		func(tattoo queries.PerformerTattoo) uuid.UUID { return tattoo.PerformerID },
		func(tattoo queries.PerformerTattoo) models.BodyModification {
			bodyMod := models.BodyModification{
				Description: tattoo.Description,
			}
			if tattoo.Location != nil {
				bodyMod.Location = *tattoo.Location
			}
			return bodyMod
		},
	)

}

// Dataloader for piercings for multiple performers
func (s *Performer) LoadPiercings(ctx context.Context, ids []uuid.UUID) ([][]models.BodyModification, []error) {
	return loadutil.Many(ids,
		func(ids []uuid.UUID) ([]queries.PerformerPiercing, error) {
			return s.queries.FindPerformerPiercingsByIds(ctx, ids)
		},
		func(piercing queries.PerformerPiercing) uuid.UUID { return piercing.PerformerID },
		func(piercing queries.PerformerPiercing) models.BodyModification {
			bodyMod := models.BodyModification{
				Description: piercing.Description,
			}
			if piercing.Location != nil {
				bodyMod.Location = *piercing.Location
			}
			return bodyMod
		},
	)

}

// Dataloader for URLs for multiple performers
func (s *Performer) LoadURLs(ctx context.Context, ids []uuid.UUID) ([][]models.URL, []error) {
	return loadutil.Many(ids,
		func(ids []uuid.UUID) ([]queries.PerformerUrl, error) {
			return s.queries.FindPerformerUrlsByIds(ctx, ids)
		},
		func(url queries.PerformerUrl) uuid.UUID { return url.PerformerID },
		func(url queries.PerformerUrl) models.URL {
			return models.URL{
				URL:    url.Url,
				SiteID: url.SiteID,
			}
		},
	)

}

func (s *Performer) GetAliases(ctx context.Context, performerID uuid.UUID) ([]string, error) {
	return s.queries.GetPerformerAliases(ctx, performerID)
}

func (s *Performer) GetTattoos(ctx context.Context, performerID uuid.UUID) ([]models.BodyModification, error) {
	tattoos, err := s.queries.GetPerformerTattoos(ctx, performerID)
	if err != nil {
		return nil, err
	}

	var result []models.BodyModification
	for _, tattoo := range tattoos {
		location := ""
		if tattoo.Location != nil {
			location = *tattoo.Location
		}

		result = append(result, models.BodyModification{
			Location:    location,
			Description: tattoo.Description,
		})
	}
	return result, nil
}

func (s *Performer) GetPiercings(ctx context.Context, performerID uuid.UUID) ([]models.BodyModification, error) {
	piercings, err := s.queries.GetPerformerPiercings(ctx, performerID)
	if err != nil {
		return nil, err
	}

	var result []models.BodyModification
	for _, piercing := range piercings {
		location := ""
		if piercing.Location != nil {
			location = *piercing.Location
		}

		result = append(result, models.BodyModification{
			Location:    location,
			Description: piercing.Description,
		})
	}
	return result, nil
}

func (s *Performer) GetURLs(ctx context.Context, performerID uuid.UUID) ([]models.URL, error) {
	urls, err := s.queries.GetPerformerURLs(ctx, performerID)
	if err != nil {
		return nil, err
	}

	var result []models.URL
	for _, url := range urls {
		result = append(result, models.URL{
			URL:    url.Url,
			SiteID: url.SiteID,
		})
	}
	return result, nil
}

// Mutations

func (s *Performer) Create(ctx context.Context, input models.PerformerCreateInput) (*models.Performer, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}

	// Populate a new performer from the input
	newPerformer := converter.PerformerCreateInputToPerformer(input)
	newPerformer.ID = id

	var performer *models.Performer
	err = s.withTxn(func(tx *queries.Queries) error {
		dbPerformer, err := tx.CreatePerformer(ctx, converter.PerformerToCreateParams(newPerformer))
		if err != nil {
			return err
		}
		performer = converter.PerformerToModelPtr(dbPerformer)

		if err := createAliases(ctx, tx, id, input.Aliases); err != nil {
			return err
		}

		if err := createURLs(ctx, tx, id, input.Urls); err != nil {
			return err
		}

		if err := createPiercings(ctx, tx, id, converter.BodyModInputToModel(input.Piercings)); err != nil {
			return err
		}

		if err := createTattoos(ctx, tx, id, converter.BodyModInputToModel(input.Tattoos)); err != nil {
			return err
		}

		return createImages(ctx, tx, id, input.ImageIds)
	})

	return performer, err
}

func (s *Performer) Update(ctx context.Context, input models.PerformerUpdateInput) (*models.Performer, error) {
	var performer *models.Performer
	err := s.withTxn(func(tx *queries.Queries) error {
		// get the existing performer and modify it
		updatedPerformer, err := s.FindByID(ctx, input.ID)
		if err != nil {
			return err
		}

		// Populate performer from the input
		converter.UpdatePerformerFromUpdateInput(updatedPerformer, input)

		dbPerformer, err := tx.UpdatePerformer(ctx, converter.PerformerToUpdateParams(*updatedPerformer))
		if err != nil {
			return err
		}
		performer = converter.PerformerToModelPtr(dbPerformer)

		// Save the aliases
		if err := updateAliases(ctx, tx, performer.ID, input.Aliases); err != nil {
			return err
		}

		// Save the URLs
		if err := updateURLs(ctx, tx, performer.ID, input.Urls); err != nil {
			return err
		}

		// Save the Tattoos
		if err := updateTattoos(ctx, tx, performer.ID, converter.BodyModInputToModel(input.Tattoos)); err != nil {
			return err
		}

		// Save the Piercings
		if err := updatePiercings(ctx, tx, performer.ID, converter.BodyModInputToModel(input.Piercings)); err != nil {
			return err
		}

		// Update images
		return updateImages(ctx, tx, performer.ID, input.ImageIds)
	})

	// Commit
	if err != nil {
		return nil, err
	}

	return performer, nil

}

func (s *Performer) Delete(ctx context.Context, id uuid.UUID) error {
	return s.queries.DeletePerformer(ctx, id)
}

func (s *Performer) Favorite(ctx context.Context, userID uuid.UUID, performerID uuid.UUID, favorite bool) error {
	performer, err := s.queries.FindPerformer(ctx, performerID)
	if err != nil {
		return fmt.Errorf("performer not found")
	}

	if performer.Deleted {
		return fmt.Errorf("performer is deleted, unable to make favorite")
	}

	if favorite {
		return s.queries.CreatePerformerFavorite(ctx, queries.CreatePerformerFavoriteParams{
			UserID:      userID,
			PerformerID: performerID,
		})
	}
	return s.queries.DeletePerformerFavorite(ctx, queries.DeletePerformerFavoriteParams{
		UserID:      userID,
		PerformerID: performerID,
	})
}

// FindExistingPerformers answers "does this performer already exist?", and since #90 it also answers
// "would the aliases I am about to add collide with somebody?".
//
// TWO QUERIES, UNIONED IN GO, rather than one query with a third OR branch. `FindExistingPerformers`
// matches on (name, disambiguation) and urls; the alias route has to consider `performer_aliases`, and
// folding it into the existing query would mean OR-ing a join into a predicate that is already a
// CASE over disambiguation. Keeping them separate means each stays readable, and the union is the one
// place where "either route matched" is expressed.
//
// THE ROUTES ARE INDEPENDENT, and the union is a UNION not an AND. An author who supplies a name AND
// aliases is asserting two things, and either one matching is a reason to warn: the name may be new
// while the alias collides (the common case -- an alias is often the only name a site uses), or the
// name may match while the aliases are all fresh. Requiring both would report nothing in both of the
// cases that matter.
//
// DEDUPLICATED BY ID, because the two queries overlap: a performer matching on BOTH name and alias
// comes back twice, and a duplicate warning listing the same performer twice reads as two problems.
// The order is stable (existing first, then alias-only) so a client rendering "you may be about to
// create X" always shows the name match ahead of the alias match.
//
// RETURNS nil FOR AN EMPTY QUERY, preserving the existing guard's meaning: a caller with nothing to
// check gets no candidates rather than every performer in the instance. Aliases alone are enough to
// ask the question, which is the whole point of #90 -- an author adding a first alias to a brand-new
// performer has supplied nothing else and still needs the warning.
func (s *Performer) FindExistingPerformers(ctx context.Context, input models.QueryExistingPerformerInput) ([]models.Performer, error) {
	urls := input.Urls

	if input.Name == nil && len(urls) == 0 && len(input.Aliases) == 0 {
		return nil, nil
	}

	rows, err := s.queries.FindExistingPerformers(ctx, queries.FindExistingPerformersParams{
		Name:           input.Name,
		Disambiguation: input.Disambiguation,
		Urls:           urls,
	})
	if err != nil {
		return nil, err
	}

	existing := converter.PerformersToModels(rows)

	// The alias route runs only when there are aliases. With none, this is exactly the check that
	// existed before #90 -- which is what makes the feature additive for every existing client.
	//
	// It takes NO name, deliberately: a submitted name is already matched by FindExistingPerformers
	// above, which pairs it with disambiguation. Passing it here as well would have meant matching names
	// WITHOUT that pairing, so two performers legitimately distinguished as "(I)" and "(II)" would both
	// be reported as conflicts.
	if len(input.Aliases) == 0 {
		return existing, nil
	}

	aliasRows, err := s.queries.FindPerformersByAlias(ctx, input.Aliases)
	if err != nil {
		return nil, err
	}

	seen := make(map[uuid.UUID]struct{}, len(existing))
	for _, performer := range existing {
		seen[performer.ID] = struct{}{}
	}

	for _, row := range aliasRows {
		if _, duplicate := seen[row.ID]; duplicate {
			continue
		}
		seen[row.ID] = struct{}{}
		existing = append(existing, converter.PerformerToModel(row))
	}

	return existing, nil
}

func (s *Performer) SearchPerformer(ctx context.Context, term string, limit *int, page *int, perPage *int, filter *models.PerformerSearchFilter) (*models.PerformerQuery, error) {
	trimmedQuery := strings.TrimSpace(strings.ToLower(term))
	performerID, err := uuid.FromString(trimmedQuery)
	if err == nil {
		var performers []models.Performer
		performer, err := s.queries.FindPerformer(ctx, performerID)
		if err == nil {
			performers = append(performers, converter.PerformerToModel(performer))
		}
		return &models.PerformerQuery{
			SearchResults: &models.PerformerSearchResults{
				Performers: performers,
				Count:      len(performers),
			},
		}, errutil.IgnoreNotFound(err)
	}

	searchLimit := 10
	searchOffset := 0

	if perPage != nil && *perPage > 0 {
		searchLimit = *perPage
	} else if limit != nil && *limit > 0 {
		searchLimit = *limit
	}

	if page != nil && *page > 1 {
		searchOffset = (*page - 1) * searchLimit
	}

	if strings.HasPrefix(trimmedQuery, "https://") || strings.HasPrefix(trimmedQuery, "http://") {
		rows, err := s.queries.FindPerformersByURL(ctx, queries.FindPerformersByURLParams{
			Url:   &trimmedQuery,
			Limit: int32(searchLimit),
		})
		performers := converter.PerformersToModels(rows)
		return &models.PerformerQuery{
			SearchResults: &models.PerformerSearchResults{
				Performers: performers,
				Count:      len(performers),
			},
		}, err
	}

	var filterGender *string
	if filter != nil {
		if filter.Gender != nil {
			genderStr := string(*filter.Gender)
			filterGender = &genderStr
		}
	}

	return &models.PerformerQuery{
		Search: &models.PerformerSearchParams{
			Term:         trimmedQuery,
			FilterGender: filterGender,
			Limit:        searchLimit,
			Offset:       searchOffset,
		},
	}, nil
}

// bm25Search wraps a ParadeDB BM25 query in a tx with plan_cache_mode=
// force_custom_plan. Without this the planner switches to a generic plan
// after 5 prepared-statement executes and pdb.score() fails with
// "Unsupported query shape".
func (s *Performer) bm25Search[T any](ctx context.Context, fn func(*queries.Queries) (T, error)) (T, error) {
	var out T
	err := s.withTxn(func(q *queries.Queries) error {
		if _, err := q.DB().Exec(ctx, "SET LOCAL plan_cache_mode = force_custom_plan"); err != nil {
			return err
		}
		var err error
		out, err = fn(q)
		return err
	})
	return out, err
}

func (s *Performer) SearchPerformerPage(ctx context.Context, params *models.PerformerSearchParams) ([]models.Performer, error) {
	ids, err := s.bm25Search(ctx, func(q *queries.Queries) ([]uuid.UUID, error) {
		return q.SearchPerformers(ctx, queries.SearchPerformersParams{
			Term:         params.Term,
			FilterGender: params.FilterGender,
			Limit:        int32(params.Limit),
			Offset:       int32(params.Offset),
		})
	})
	if err != nil {
		return nil, err
	}

	performerPtrs, _ := s.LoadIds(ctx, ids)
	performers := make([]models.Performer, 0, len(performerPtrs))
	for _, p := range performerPtrs {
		if p != nil {
			performers = append(performers, *p)
		}
	}
	return performers, nil
}

func (s *Performer) SearchPerformerCount(ctx context.Context, params *models.PerformerSearchParams) (int, error) {
	raw, err := s.bm25Search(ctx, func(q *queries.Queries) (any, error) {
		return q.CountPerformerSearchMatches(ctx, queries.CountPerformerSearchMatchesParams{
			Term:         params.Term,
			FilterGender: params.FilterGender,
		})
	})
	if err != nil {
		return 0, err
	}
	return parseParadeDBCount(raw), nil
}

func (s *Performer) SearchPerformerFacets(ctx context.Context, params *models.PerformerSearchParams) (*models.PerformerSearchFacets, error) {
	raw, err := s.bm25Search(ctx, func(q *queries.Queries) (any, error) {
		return q.GetPerformerSearchFacets(ctx, queries.GetPerformerSearchFacetsParams{
			Term:         params.Term,
			FilterGender: params.FilterGender,
		})
	})
	if err != nil {
		return nil, err
	}
	return parsePerformerFacets(raw), nil
}

type paradeDBCountResult struct {
	Value float64 `json:"value"`
}

func parseParadeDBCount(raw any) int {
	if raw == nil {
		return 0
	}
	jsonBytes, err := json.Marshal(raw)
	if err != nil {
		return 0
	}
	var result paradeDBCountResult
	if err := json.Unmarshal(jsonBytes, &result); err != nil {
		return 0
	}
	return int(result.Value)
}

type paradeDBFacetResult struct {
	Buckets []paradeDBBucket `json:"buckets"`
}

type paradeDBBucket struct {
	Key      string `json:"key"`
	DocCount int    `json:"doc_count"`
}

func parsePerformerFacets(genderFacetsRaw any) *models.PerformerSearchFacets {
	facets := &models.PerformerSearchFacets{}

	if genderFacetsRaw != nil {
		if genderBytes, err := json.Marshal(genderFacetsRaw); err == nil {
			var genderResult paradeDBFacetResult
			if err := json.Unmarshal(genderBytes, &genderResult); err == nil {
				for _, bucket := range genderResult.Buckets {
					if gender := models.GenderEnum(bucket.Key); gender.IsValid() {
						facets.Genders = append(facets.Genders, models.GenderFacet{
							Gender: gender,
							Count:  bucket.DocCount,
						})
					}
				}
			}
		}
	}

	return facets
}

func (s *Performer) LoadIsFavorite(ctx context.Context, userID uuid.UUID, ids []uuid.UUID) ([]bool, []error) {
	return loadutil.One(ids,
		func(ids []uuid.UUID) ([]queries.FindPerformerFavoritesByIdsRow, error) {
			return s.queries.FindPerformerFavoritesByIds(ctx, queries.FindPerformerFavoritesByIdsParams{PerformerIds: ids, UserID: userID})
		},
		func(favorite queries.FindPerformerFavoritesByIdsRow) uuid.UUID { return favorite.PerformerID },
		func(favorite queries.FindPerformerFavoritesByIdsRow) bool { return favorite.IsFavorite },
	)

}
