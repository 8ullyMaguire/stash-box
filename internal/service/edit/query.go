package edit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	sq "github.com/Masterminds/squirrel"
	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/models"
	queryhelper "github.com/stashapp/stash-box/internal/service/query"
)

func (s *Edit) QueryCount(ctx context.Context, filter models.EditQueryInput) (int, error) {
	// ANONYMOUS IS A REAL CASE, and the same shape as `scene.QueryForPerformer`: with `public_access` on,
	// every `@hasRole(READ)` query reaches here with no user in context, and `GetCurrentUser` returns nil.
	// Confirmed against the live instance, whose stack named this line.
	//
	// `uuid.Nil` is the truthful answer rather than a placeholder. The ID is used only to ask "what can THIS
	// user see" -- their votes, their submissions, their favourites -- and an anonymous visitor has none of
	// those, so the zero UUID matches nothing, which is correct. It cannot accidentally hide a row either
	// way: `edits.user_id` is `uuid not null`, so `!= uuid.Nil` excludes nothing that exists.
	userID := uuid.Nil
	if user := auth.GetCurrentUser(ctx); user != nil {
		userID = user.ID
	}

	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar)
	query, err := s.buildEditQuery(psql, filter, userID, true)
	if err != nil {
		return 0, err
	}

	return queryhelper.ExecuteCount(ctx, query, s.queries.DB(), "QueryEditsCount")
}

func (s *Edit) QueryEdits(ctx context.Context, filter models.EditQueryInput) ([]models.Edit, error) {
	// ANONYMOUS IS A REAL CASE, and the same shape as `scene.QueryForPerformer`: with `public_access` on,
	// every `@hasRole(READ)` query reaches here with no user in context, and `GetCurrentUser` returns nil.
	// Confirmed against the live instance, whose stack named this line.
	//
	// `uuid.Nil` is the truthful answer rather than a placeholder. The ID is used only to ask "what can THIS
	// user see" -- their votes, their submissions, their favourites -- and an anonymous visitor has none of
	// those, so the zero UUID matches nothing, which is correct. It cannot accidentally hide a row either
	// way: `edits.user_id` is `uuid not null`, so `!= uuid.Nil` excludes nothing that exists.
	userID := uuid.Nil
	if user := auth.GetCurrentUser(ctx); user != nil {
		userID = user.ID
	}

	psql := sq.StatementBuilder.PlaceholderFormat(sq.Dollar)
	query, err := s.buildEditQuery(psql, filter, userID, false)
	if err != nil {
		return nil, err
	}

	// Apply sort
	//
	// The column is chosen by an EXPLICIT switch, not by lowercasing the enum value. The GraphQL name and the
	// column name disagree for the vote sort -- `vote_count` in the schema, `votes` in the database
	// (migration 05) -- so lowercasing emits `ORDER BY edits.vote_count`: a runtime SQL error on every call,
	// never a compile error, and therefore invisible to vet, gofmt and the compiler.
	//
	// The default is an error rather than a fallback to created_at. A sort nobody asked for is better than a
	// sort that silently disagrees with the request, and gqlgen generates an `_UNKNOWN` sentinel so an
	// unrecognised value is genuinely reachable.
	var sortField string
	switch filter.Sort {
	case models.EditSortEnumCreatedAt:
		sortField = "created_at"
	case models.EditSortEnumUpdatedAt, models.EditSortEnumClosedAt:
		// Nullable columns, so COALESCE below keeps them in one contiguous order instead of
		// grouping every NULL at one end.
		sortField = strings.ToLower(filter.Sort.String())
	case models.EditSortEnumVoteCount:
		// NOT `vote_count`. The denormalised score lives in `edits.votes`, kept current by the
		// `update_vote_count()` trigger from migration 17, which sums ACCEPT as +1 and REJECT as -1.
		// Sorting by it therefore needs no join to `edit_votes`.
		sortField = "votes"
	case "":
		sortField = "created_at"
	default:
		return nil, fmt.Errorf("unhandled edit sort %q", filter.Sort.String())
	}

	sortDir := "DESC"
	if filter.Direction != "" {
		sortDir = strings.ToUpper(filter.Direction.String())
	}

	// Special handling for closed_at and updated_at - use created_at as fallback
	if filter.Sort == models.EditSortEnumClosedAt || filter.Sort == models.EditSortEnumUpdatedAt {
		query = query.OrderBy(fmt.Sprintf("COALESCE(edits.%s, edits.created_at) %s, edits.id %s", sortField, sortDir, sortDir))
	} else {
		query = query.OrderBy(fmt.Sprintf("edits.%s %s, edits.id %s", sortField, sortDir, sortDir))
	}

	// Apply pagination
	query = queryhelper.ApplyPagination(query, filter.Page, filter.PerPage)

	ids, err := queryhelper.ExecuteIDQuery(ctx, query, s.queries.DB(), "QueryEdits")
	if err != nil {
		return nil, err
	}

	editPtrs, loadErrs := s.LoadIds(ctx, ids)
	for _, loadErr := range loadErrs {
		if loadErr != nil {
			return nil, loadErr
		}
	}
	edits := make([]models.Edit, 0, len(editPtrs))
	for _, edit := range editPtrs {
		if edit != nil {
			edits = append(edits, *edit)
		}
	}

	return edits, nil
}

func (s *Edit) buildEditQuery(psql sq.StatementBuilderType, filter models.EditQueryInput, userID uuid.UUID, forCount bool) (sq.SelectBuilder, error) {
	var query sq.SelectBuilder
	if forCount {
		// No filter fans out rows, so DISTINCT would only add a sort of every
		// matching id. The one join, edit_votes, is unique per (edit, user).
		query = psql.Select("COUNT(*)").From("edits")
	} else {
		query = psql.Select("edits.id").From("edits")
	}

	// Filter by voted status
	if filter.Voted != nil && *filter.Voted != "" {
		switch *filter.Voted {
		case models.UserVotedFilterEnumNotVoted:
			query = query.Where(
				"NOT EXISTS (SELECT 1 FROM edit_votes WHERE edit_id = edits.id AND user_id = ?)",
				userID,
			)
		default:
			query = query.
				Join("edit_votes ON edits.id = edit_votes.edit_id").
				Where(sq.Eq{"edit_votes.user_id": userID, "edit_votes.vote": filter.Voted.String()})
		}
	}

	// Filter by target ID
	if filter.TargetID != nil {
		if filter.TargetType == nil || *filter.TargetType == "" {
			return query, errors.New("TargetType is required when TargetID filter is used")
		}

		jsonID, _ := json.Marshal(*filter.TargetID)
		targetType := strings.ToLower(filter.TargetType.String())

		switch *filter.TargetType {
		case models.TargetTypeEnumPerformer:
			subquery := fmt.Sprintf(`
				edits.id IN (
					SELECT id FROM edits E WHERE E.data->'merge_sources' @> ?
					UNION
					SELECT edit_id FROM %s_edits WHERE %s_id = ?
					UNION
					SELECT id FROM edits E
					WHERE jsonb_path_query_array(data, '$.new_data.added_performers[*].performer_id') @> ?
					AND E.status = 'PENDING' AND E.target_type = 'SCENE'
				)`, targetType, targetType)
			query = query.Where(sq.Expr(subquery, string(jsonID), *filter.TargetID, string(jsonID)))
		case models.TargetTypeEnumStudio:
			subquery := fmt.Sprintf(`
				edits.id IN (
					SELECT id FROM edits E WHERE E.data->'merge_sources' @> ?
					UNION
					SELECT edit_id FROM %s_edits WHERE %s_id = ?
					UNION
					SELECT id FROM edits E
					WHERE E.status = 'PENDING' AND E.target_type = 'SCENE'
					AND E.data->'new_data'->'studio_id' @> ?
				)`, targetType, targetType)
			query = query.Where(sq.Expr(subquery, string(jsonID), *filter.TargetID, string(jsonID)))
		case models.TargetTypeEnumTag:
			subquery := fmt.Sprintf(`
				edits.id IN (
					SELECT id FROM edits E WHERE E.data->'merge_sources' @> ?
					UNION
					SELECT edit_id FROM %s_edits WHERE %s_id = ?
					UNION
					SELECT id FROM edits E
					WHERE E.status = 'PENDING' AND E.target_type = 'SCENE'
					AND E.data->'new_data'->'added_tags' @> ?
				)`, targetType, targetType)
			query = query.Where(sq.Expr(subquery, string(jsonID), *filter.TargetID, string(jsonID)))
		default:
			subquery := fmt.Sprintf(`
				edits.id IN (
					SELECT id FROM edits E WHERE E.data->'merge_sources' @> ?
					UNION
					SELECT edit_id FROM %s_edits WHERE %s_id = ?
				)`, targetType, targetType)
			query = query.Where(sq.Expr(subquery, string(jsonID), *filter.TargetID))
		}
	} else if filter.TargetType != nil && *filter.TargetType != "" {
		query = query.Where(sq.Eq{"target_type": filter.TargetType.String()})
	}

	// Filter by favorite status
	if filter.IsFavorite != nil && *filter.IsFavorite {
		// Studio favorites are matched against a scene's studio, either the
		// favorited studio itself or that studio's parent (#337). Favoriting a
		// network and not seeing its sub-studios' scene edits meant favoriting
		// every sub-studio by hand, which is not what favoriting a network
		// means. The parent arm is the same one-level traversal the performer
		// studio filter uses (#974) and the scene query's ParentStudio filter
		// uses, so all three agree on what a network contains.
		//
		// studios.parent_studio_id covers the child arm; joining scenes to
		// studios and comparing studios.parent_studio_id covers the network arm.
		favoriteClause := `
			edits.id IN (
				(SELECT TE.edit_id FROM studio_favorites TF JOIN studio_edits TE ON TF.studio_id = TE.studio_id WHERE TF.user_id = ?)
				UNION
				(SELECT PE.edit_id FROM performer_favorites PF JOIN performer_edits PE ON PF.performer_id = PE.performer_id WHERE PF.user_id = ?)
				UNION
				(SELECT SE.edit_id FROM studio_favorites TF
				 JOIN scenes S ON TF.studio_id = S.studio_id
				 JOIN scene_edits SE ON S.id = SE.scene_id WHERE TF.user_id = ?)
				UNION
				(SELECT SE.edit_id FROM studio_favorites TF
				 JOIN studios TS ON TS.parent_studio_id = TF.studio_id
				 JOIN scenes S ON TS.id = S.studio_id
				 JOIN scene_edits SE ON S.id = SE.scene_id WHERE TF.user_id = ?)
				UNION
				(SELECT E.id FROM performer_favorites PF JOIN edits E ON E.data->'merge_sources' @> to_jsonb(PF.performer_id::TEXT)
				 WHERE E.target_type = 'PERFORMER' AND E.operation = 'MERGE' AND PF.user_id = ?)
				UNION
				(SELECT E.id FROM performer_favorites PF JOIN edits E
				 ON jsonb_path_query_array(E.data, '$.new_data.added_performers[*].performer_id') @> to_jsonb(PF.performer_id::TEXT)
				 OR jsonb_path_query_array(E.data, '$.new_data.removed_performers[*].performer_id') @> to_jsonb(PF.performer_id::TEXT)
				 WHERE E.target_type = 'SCENE' AND PF.user_id = ?)
				UNION
				(SELECT E.id FROM studio_favorites TF JOIN edits E
				 ON data->'new_data'->>'studio_id' = TF.studio_id::TEXT OR data->'old_data'->>'studio_id' = TF.studio_id::TEXT
				 WHERE E.target_type = 'SCENE' AND TF.user_id = ?)
			)
		`
		query = query.Where(sq.Expr(favoriteClause,
			userID, userID, userID, userID, userID, userID, userID))
	}

	// Simple filters
	if filter.UserID != nil {
		query = query.Where(sq.Eq{"edits.user_id": *filter.UserID})
	}
	if filter.Status != nil {
		query = query.Where(sq.Eq{"status": filter.Status.String()})
	}
	if filter.Operation != nil {
		query = query.Where(sq.Eq{"operation": filter.Operation.String()})
	}
	if filter.Applied != nil {
		query = query.Where(sq.Eq{"applied": *filter.Applied})
	}
	if filter.IsBot != nil {
		query = query.Where(sq.Eq{"bot": *filter.IsBot})
	}
	if filter.IncludeUserSubmitted != nil && !*filter.IncludeUserSubmitted {
		query = query.Where(sq.NotEq{"edits.user_id": userID})
	}

	return query, nil
}
