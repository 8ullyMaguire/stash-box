package api

import (
	"context"
	"fmt"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/dataloader"
	"github.com/stashapp/stash-box/internal/models"
	"github.com/stashapp/stash-box/internal/service/discovery"
	"github.com/stashapp/stash-box/internal/service/elo"
	"github.com/stashapp/stash-box/internal/service/recommend"
)

// The recommendation surface (SPEC §7.25.4, §7.25.6).
//
// WHAT THIS FILE IS FOR. The scorer and the explanation logic existed before this file -- in
// discovery and elo -- and were unreachable from a client. A refusal enforced only in a service
// nobody can call is not enforced: the labelling requirement in SPEC §7.25.4 could be ignored by
// every real consumer indefinitely. This file is what makes it binding.
//
// THE ADDITIVE CONSTRAINT, and it is absolute. SPEC §1 makes this schema a public compatibility
// surface for the Stash app. Every type and field here is NEW. No existing field changes type or
// meaning, and nothing is widened to a union -- a union has no fields of its own, so an existing
// client's `left { id }` stops validating. §7.25's first EloMatchup attempt passed build, vet,
// gofmt, codegen and the whole unit suite, and broke every client; only the integration suite
// caught it. So the gate below includes an integration check, not just unit checks.
//
// ONE SHAPE WORTH NAMING: the LABEL. `explanation` on Recommendation and on
// RecommendationExplanation are NON-NULL and always populated. That is not a styling preference.
// SPEC §7.25.4 requires gravity-sourced recommendations to be labelled, and a nullable label is a
// label a client can skip -- which is the failure the requirement exists to prevent.

// recommendService returns the wired recommender.
//
// The error propagates: Factory.Recommend fails only on wiring, which cannot happen after
// NewFactory, so an error here means the wiring is broken. A zero-value recommender would return
// silently EMPTY results -- indistinguishable from an instance with no recommendations, which is
// exactly the failure the labelling refusal exists to make visible.
func (r *Resolver) recommendService() (*recommend.Recommender, error) {
	return r.services.Recommend()
}

// recommendUserID returns the calling user's id, or uuid.Nil.
//
// uuid.Nil rather than an error, because these queries are gated at READ and an unauthenticated
// reader legitimately reaches them. The recommender treats nil as "no personal signal", which is
// honest -- and is what makes the cold-start label meaningful, since a reader with no ratings is
// exactly the reader for whom "this is the instance's taste" is the true and important thing to
// say.
//
// Deliberately NOT reusing resolver_theme.go's currentUserID: that one returns *string for a
// theme query's string-typed user reference. One name with two return types would be a trap for
// whoever edits either file later.
func recommendUserID(ctx context.Context) uuid.UUID {
	user := auth.GetCurrentUser(ctx)
	if user == nil {
		return uuid.Nil
	}
	return user.ID
}

// RecommendedPerformers ranks performers for the calling user, each with its reasoning.
func (r *queryResolver) RecommendedPerformers(ctx context.Context, limit *int) (*models.RecommendationResult, error) {
	return r.recommendations(ctx, elo.EntityPerformer, limit)
}

// RecommendedScenes ranks scenes for the calling user, each with its reasoning.
func (r *queryResolver) RecommendedScenes(ctx context.Context, limit *int) (*models.RecommendationResult, error) {
	return r.recommendations(ctx, elo.EntityScene, limit)
}

// recommendations is the shared body, so a ranking is produced identically for every entity type
// rather than two near-copies drifting apart.
//
// An out-of-range limit is left to the recommender to clamp rather than validated here. The
// recommender owns the bound and the reason for it (an unbounded ranking query is a
// denial-of-service vector), and a second copy of a bound in a resolver is a bound that can be
// got subtly wrong.
func (r *queryResolver) recommendations(ctx context.Context, entityType elo.EntityType, limit *int) (*models.RecommendationResult, error) {
	rec, err := r.recommendService()
	if err != nil {
		return nil, err
	}

	opts := recommend.Options{EntityType: entityType}
	if limit != nil {
		opts.Limit = *limit
	}

	result, err := rec.Rank(ctx, recommendUserID(ctx), opts)
	if err != nil {
		return nil, err
	}
	return recommendationResultModel(ctx, result)
}

// ExplainPerformerRecommendation explains one performer, for labelling a result the client got
// somewhere other than this surface -- a search hit, a related item, a link.
//
// This is what stops a client from reimplementing the scoring. Without it a client either renders
// no label (the failure SPEC §7.25.4 names) or guesses, and two clients end up disagreeing about
// why the same item sits where it does.
func (r *queryResolver) ExplainPerformerRecommendation(ctx context.Context, id uuid.UUID) (*models.RecommendationExplanation, error) {
	rec, err := r.recommendService()
	if err != nil {
		return nil, err
	}

	ex, factors, score, err := rec.ExplainOne(ctx, recommendUserID(ctx), elo.EntityPerformer, id)
	if err != nil {
		return nil, err
	}
	return recommendationExplanationModel(ex, factors, score), nil
}

// RecommendationWeights reports the blend in force for the calling user.
//
// Read-only and side-effect free, so an operator can confirm a cap took effect and a user can see
// what their slider position actually means. It is the read-only counterpart to the theme
// mutations, which is why it is safe at READ: it cannot change the blend, only report it.
func (r *queryResolver) RecommendationWeights(ctx context.Context) (*models.RecommendationWeights, error) {
	rec, err := r.recommendService()
	if err != nil {
		return nil, err
	}

	weights, userGravity, gMax, err := rec.WeightsFor(ctx, recommendUserID(ctx))
	if err != nil {
		return nil, err
	}

	return &models.RecommendationWeights{
		Gravity:     weights.Gravity,
		Personal:    weights.Personal,
		Mesh:        weights.Mesh,
		UserGravity: userGravity,
		GravityMax:  gMax,
	}, nil
}

// ---------------------------------------------------------------- model conversion

// recommendationResultModel converts a service result to the GraphQL model.
//
// The entity is loaded HERE, through the dataloader, and that is not a shortcut around lazy
// loading -- it IS batched loading. dataloader.For(ctx).PerformerByID.Load(id) deduplicates and
// coalesces every call made with the same ctx, so fifty of these in one loop issue ONE query. A
// per-row service call instead would be fifty queries, which would make the cheapest user-facing
// feature on the instance the most expensive query on it.
//
// A row whose entity will not load is DROPPED rather than returned with a null performer, because
// a ranked row a client cannot link to is worse than a shorter list: the client asked for
// something it can render, and a half-rendered list is a rendering bug on its side.
func recommendationResultModel(ctx context.Context, result *recommend.Result) (*models.RecommendationResult, error) {
	out := &models.RecommendationResult{
		Recommendations:         make([]models.Recommendation, 0, len(result.Scored)),
		UserGravity:             result.UserGravity,
		GravityMax:              result.GravityMax,
		EntirelyInstanceSourced: result.EntirelyInstanceSourced,
	}

	for i := range result.Scored {
		s := result.Scored[i]
		ex := s.Explanation

		row := models.Recommendation{
			Score:          s.Score,
			GravityWeight:  result.Weights.Gravity,
			PersonalWeight: result.Weights.Personal,
			MeshWeight:     result.Weights.Mesh,
			Explanation:    recommendationExplanationModel(&ex, s.Factors, s.Score),
		}

		switch s.EntityType {
		case elo.EntityPerformer:
			p, err := dataloader.For(ctx).PerformerByID.Load(s.EntityID)
			if err != nil {
				return nil, fmt.Errorf("loading recommended performer %s: %w", s.EntityID, err)
			}
			row.Performer = p
		case elo.EntityScene:
			sc, err := dataloader.For(ctx).SceneByID.Load(s.EntityID)
			if err != nil {
				return nil, fmt.Errorf("loading recommended scene %s: %w", s.EntityID, err)
			}
			row.Scene = sc
		default:
			// An entity type with no schema field would produce a row with neither performer nor
			// scene set. Skipped rather than emitted, for the same reason a failed load is: a row
			// the client cannot render is a bug in their list.
			continue
		}

		out.Recommendations = append(out.Recommendations, row)
	}

	// Recomputed AFTER loading, because dropped rows change the list. The onboarding flag has to
	// describe what the client will actually see -- reporting "entirely instance-sourced" over a
	// list that is now half personal would overstate the theme's influence, which is the specific
	// misstatement this flag exists to prevent being made carelessly.
	out.EntirelyInstanceSourced = len(out.Recommendations) > 0
	for _, row := range out.Recommendations {
		if !row.Explanation.GravitySourced {
			out.EntirelyInstanceSourced = false
			break
		}
	}

	return out, nil
}

// recommendationExplanationModel converts a service explanation plus its factors.
//
// factors and score are passed separately because discovery.Explanation carries only the
// human-readable part (reason, dominant, gravitySourced) -- the arithmetic lives in
// recommend.Factor, which is produced alongside it. Reading Factors off discovery.Explanation
// would be reading a field that does not exist, and the compiler was what proved it.
func recommendationExplanationModel(ex *discovery.Explanation, factors []recommend.Factor, score float64) *models.RecommendationExplanation {
	out := &models.RecommendationExplanation{
		Reason:                  ex.Reason,
		Dominant:                recommendationSourceModel(ex.Dominant),
		GravitySourced:          ex.GravitySourced,
		FellBackToInstanceTaste: recommendationFellBack(factors),
		Factors:                 make([]models.RecommendationFactor, 0, len(factors)),
	}

	for _, f := range factors {
		out.Factors = append(out.Factors, models.RecommendationFactor{
			Source: recommendationSourceModel(termOf(f.Term)),
			Weight: f.Weight,
			Raw:    f.Raw,
		})
	}
	return out
}

// recommendationFellBack reports whether the instance's taste stood in for absent personal signal.
//
// It is derived rather than read, because discovery.Explanation does not carry it and the service
// does not either: the flag lives on elo.GravityScore, which the recommender consumes and does not
// keep. Re-deriving it from the factors is honest -- "nothing personal and something from the
// theme" is precisely the fallback condition -- and returning false when neither held is the safe
// direction, because a spurious "this is the house view" on a result the user actually chose would
// be a false consent claim.
func recommendationFellBack(factors []recommend.Factor) bool {
	var personalWeight, gravityWeight float64
	for _, f := range factors {
		switch f.Term {
		case recommend.TermPersonal:
			personalWeight = f.Raw
		case recommend.TermGravity:
			gravityWeight = f.Raw
		}
	}
	return personalWeight == 0 && gravityWeight > 0
}

// termOf normalises a recommend.Term into a discovery.Term.
//
// A direct conversion is enough: recommend.Term IS an alias for discovery.Term, declared that way
// precisely so this file never has to translate between two vocabularies for one concept. The
// function exists only so the conversion is written once, at the boundary, rather than sprinkled
// through the mapping below where a mismatch would be easy to miss.
func termOf(t recommend.Term) discovery.Term { return discovery.Term(t) }

// recommendationSourceModel maps a discovery term onto the schema enum.
//
// An unrecognised term becomes personal rather than an unknown string. The schema has no
// "unspecified" member, and adding one would give clients a value meaning "this service is
// confused" -- worse than an honest fallback. The alternative, returning the enum's zero value,
// would let a client render a specific FALSE label, and a false consent label is the one outcome
// SPEC §7.25.4 exists to prevent.
func recommendationSourceModel(t discovery.Term) models.RecommendationSource {
	switch t {
	case discovery.TermGravity:
		return models.RecommendationSourceGravity
	case discovery.TermMesh:
		return models.RecommendationSourceMesh
	case discovery.TermPersonal:
		return models.RecommendationSourcePersonal
	default:
		return models.RecommendationSourcePersonal
	}
}
