// Package recommend turns the theme, a user's taste and peer demand into a RANKED, EXPLAINED
// list.
//
// SPEC §7.25.4, and the third of the theme feature's three refusals. The other two are bounded
// (gravity ranks, never filters) and unbypassable (the operator's cap). This one is about
// honesty: every result carries WHY it is there, because a user who cannot tell whether an item
// is there because they rated its like or because an admin's theme pulled it up cannot
// meaningfully consent to any of it.
//
// LAYERING, per SPEC §3.1: resolvers -> services -> generated queries. This package sits at the
// service layer and composes existing services rather than re-reading their tables.
//
// WHAT THIS DOES NOT DO, and each for a reason:
//   - It does not FILTER. An entity the theme dislikes stays in the results at a lower score. A
//     theme that could remove results would be censorship wearing a ranking veneer.
//   - It does not reimplement the scoring. elo.Gravity is the scorer, discovery.Weights is the
//     blend, elo.VoterWeight is trust, and config.ClampThemeShare is the operator's cap. Four
//     packages own those; this one composes them, because a fifth copy of a bound is a bound that
//     stops holding.
//   - It does not invent a taste scorer. elo owns taste and this package reads it through
//     Elo.TasteVectorFor, which is also the only place the "three votes is not evidence"
//     judgement lives.
package recommend

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/discovery"
	"github.com/stashapp/stash-box/internal/service/elo"
	"github.com/stashapp/stash-box/internal/service/theme"
)

// Term names the signal that decided a result. Aliased to discovery.Term so a caller holding a
// discovery.Explanation does not have to translate between two vocabularies for one concept.
//
// There is deliberately NO mixed term. discovery.Explain always names a single dominant one,
// so a fourth value here would be a case the scorer cannot produce -- and a label a client
// would have to handle for a state that never occurs.
type Term = discovery.Term

const (
	TermGravity  = discovery.TermGravity
	TermPersonal = discovery.TermPersonal
	TermMesh     = discovery.TermMesh
)

// Factor is one signal's contribution, so a client can explain a score rather than assert one.
type Factor struct {
	Term Term
	// Weight is this term's contribution to the final score, in [0,1].
	Weight float64
	// Raw is the underlying signal before the blend, in [0,1].
	Raw float64
}

// Scored is one ranked candidate with its reasoning.
type Scored struct {
	EntityID    uuid.UUID
	EntityType  elo.EntityType
	Score       float64
	Explanation discovery.Explanation
	Factors     []Factor
}

// Result is a ranked list plus the blend that produced it.
type Result struct {
	Scored []Scored
	// Weights is the blend actually used, after the cap. Reported so a client can render the
	// slider next to the results it produced rather than leaving the user to guess.
	Weights discovery.Weights
	// UserGravity is the caller's slider position, in [0,1].
	UserGravity float64
	// GravityMax is the instance's ceiling, so a client can distinguish "the cap is 0.5" from
	// "the cap is 0.5 and gravity is currently 0.25".
	GravityMax float64
	// EntirelyInstanceSourced is true when every result is instance-sourced because the caller
	// has no personal signal. The operator's onboarding signal.
	EntirelyInstanceSourced bool
}

// Recommender ranks candidates. It holds no state beyond its dependencies.
type Recommender struct {
	elo     *elo.Elo
	theme   *theme.Service
	querier queries.Querier
}

// New returns a Recommender.
//
// Both dependencies are required rather than optional, because both are load-bearing for
// correctness rather than conveniences: elo supplies the taste vector AND the candidate set
// (VoterWeight and Leaderboard are the only implementations of those rules), and theme supplies
// the operator's vector. A Recommender missing either would have to reimplement a judgement, and
// a reimplemented judgement is the thing this package exists to avoid.
func New(e *elo.Elo, t *theme.Service, q queries.Querier) (*Recommender, error) {
	if e == nil {
		return nil, fmt.Errorf("recommend: an elo service is required")
	}
	if t == nil {
		return nil, fmt.Errorf("recommend: a theme service is required")
	}
	if q == nil {
		// The querier is required rather than optional because it is the only way to read a
		// voter's trust inputs. Computing a trust weight without it would mean reimplementing
		// elo.VoterWeight's rules, and a reimplemented trust weight is a trust weight that can
		// disagree with the one elo uses when recording a vote.
		return nil, fmt.Errorf("recommend: a querier is required")
	}
	return &Recommender{elo: e, theme: t, querier: q}, nil
}

// Options is what a ranking call needs beyond the user.
type Options struct {
	EntityType elo.EntityType
	Limit      int
}

// Rank produces the calling user's ranked candidates of one entity type.
//
// CANDIDATES COME FROM THE LEADERBOARD, not a similarity scan, and the two consequences are
// deliberate. It bounds the work: one indexed query, versus scoring every performer on a large
// instance as a full scan of the entity table times three signal lookups. And it means the
// candidate set is the WELL-OBSERVED entities, because Elo.Leaderboard breaks near-ties by
// observation -- a three-vote rating and a three-hundred-vote one both appear, and the latter
// wins. Recommending an entity nobody has rated would be recommending noise.
//
// The cost is that a user with narrow taste is never shown the obscure performer they would
// love. That is the right trade for a first version: a confidently wrong recommendation is worse
// than a missing obvious one, and SPEC §7.25.4's own framing is "popular here, and you rated
// its like".
//
// THE POOL IS OVER-FETCHED, three times the limit with a floor of 30. The leaderboard's ordering
// is by rankable rating; the blend may put a lower-rated candidate first, so a list truncated at
// the leaderboard's own cut-off would never show it. Without the over-fetch, the blend could only
// ever reorder what the leaderboard already picked.
func (r *Recommender) Rank(ctx context.Context, userID uuid.UUID, opts Options) (*Result, error) {
	if !opts.EntityType.Valid() {
		return nil, fmt.Errorf("%w: %q", elo.ErrUnknownEntityType, opts.EntityType)
	}
	if opts.Limit <= 0 || opts.Limit > 200 {
		// Bounded for the reason Elo.Leaderboard bounds itself: an unbounded ranking query is a
		// denial-of-service vector, and 200 exceeds what any UI renders.
		opts.Limit = 50
	}

	weights, userGravity, gMax, err := r.WeightsFor(ctx, userID)
	if err != nil {
		return nil, err
	}

	themeVector, err := r.themeVector(ctx)
	if err != nil {
		return nil, err
	}
	taste, err := r.tasteVector(ctx, userID)
	if err != nil {
		return nil, err
	}
	trust := r.trustWeight(ctx, userID)

	pool := opts.Limit * 3
	if pool < 30 {
		pool = 30
	}
	board, err := r.elo.Leaderboard(ctx, opts.EntityType, pool)
	if err != nil {
		// elo.ErrNoRatings means no entity of this type has ever been rated. elo returns it as a
		// distinct error on purpose -- for a leaderboard query, "nothing has been voted on yet"
		// and "here are zero results" are different answers and only one deserves an empty state.
		//
		// That reasoning does not transfer to a RECOMMENDATION FEED. recommendedPerformers is
		// what every client renders on first load, and on a fresh instance it would otherwise be
		// a GraphQL error -- forcing an error branch into every consumer's render path for the
		// most ordinary state there is, and making an instance with no data indistinguishable
		// from an instance that is broken.
		//
		// So the state is translated HERE, and only here. The schema promises
		// `recommendations: [Recommendation!]!`: non-null, so empty is legal and absent is not.
		// An error is not an empty list.
		if errors.Is(err, elo.ErrNoRatings) {
			return &Result{
				Scored:      nil,
				Weights:     weights,
				UserGravity: userGravity,
				GravityMax:  gMax,
				// FALSE, not true: nothing is entirely instance-sourced when there is nothing
				// at all. Reporting true here would tell an operator their empty feed is
				// "entirely the house view", which is a claim about influence and there has been
				// none.
				EntirelyInstanceSourced: false,
			}, nil
		}
		return nil, err
	}

	scored := make([]Scored, 0, len(board.Entries))
	for _, entry := range board.Entries {
		// The entity type comes from the Leaderboard, not from the entry: LeaderboardEntry
		// carries no EntityType field because the caller already asked for one type.
		s := r.score(opts.EntityType, entry.EntityID, weights, themeVector, taste, trust)
		scored = append(scored, s)
	}

	// Rank by score, then by id for a STABLE order. Without the tie-break two candidates with
	// identical scores can swap between calls, and a list whose order changes when nothing did
	// reads as the system being erratic.
	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].Score != scored[j].Score {
			return scored[i].Score > scored[j].Score
		}
		return scored[i].EntityID.String() < scored[j].EntityID.String()
	})
	if len(scored) > opts.Limit {
		scored = scored[:opts.Limit]
	}

	// The onboarding signal, computed AFTER truncation so it describes the list the user
	// actually sees rather than the pool. A pool that was mostly personal with one fallback row
	// at the end is not an entirely-instance-sourced feed.
	entirely := len(scored) > 0
	for _, s := range scored {
		if !s.Explanation.GravitySourced {
			entirely = false
			break
		}
	}

	return &Result{
		Scored:                  scored,
		Weights:                 weights,
		UserGravity:             userGravity,
		GravityMax:              gMax,
		EntirelyInstanceSourced: entirely,
	}, nil
}

// ExplainOne produces the reasoning for a single entity, without ranking anything.
//
// This exists so a client can label a result it obtained SOMEWHERE ELSE -- a search hit, a
// related item, a link -- with the same reasoning the ranked surface would have used. Without it
// a client either renders no label (the failure this package exists to prevent) or reimplements
// the scoring, which is how two clients end up disagreeing about why the same item sits where it
// does.
//
// A non-nil explanation with a zero score is a legitimate answer for an entity with no signals:
// "nothing recommends this" is information, and returning nil would make it indistinguishable from
// "no such entity".
func (r *Recommender) ExplainOne(ctx context.Context, userID uuid.UUID, entityType elo.EntityType, entityID uuid.UUID) (*discovery.Explanation, []Factor, float64, error) {
	if !entityType.Valid() {
		return nil, nil, 0, fmt.Errorf("%w: %q", elo.ErrUnknownEntityType, entityType)
	}

	weights, _, _, err := r.WeightsFor(ctx, userID)
	if err != nil {
		return nil, nil, 0, err
	}
	themeVector, err := r.themeVector(ctx)
	if err != nil {
		return nil, nil, 0, err
	}
	taste, err := r.tasteVector(ctx, userID)
	if err != nil {
		return nil, nil, 0, err
	}
	trust := r.trustWeight(ctx, userID)

	s := r.score(entityType, entityID, weights, themeVector, taste, trust)
	return &s.Explanation, s.Factors, s.Score, nil
}

// WeightsFor reports the blend in force for a user, without ranking anything. Side-effect free,
// so an operator can confirm a cap took effect and a user can see what their slider means.
//
// The slider is the USER's choice and the cap is the OPERATOR's ceiling, and both apply: the
// blend is built from the slider and then ClampGravity bounds it. That ordering is what makes the
// cap unbypassable through this path -- a user cannot move their slider past the ceiling because
// the ceiling is applied afterwards, by config.ClampThemeShare via discovery.
func (r *Recommender) WeightsFor(ctx context.Context, userID uuid.UUID) (discovery.Weights, float64, float64, error) {
	gMax := discovery.GMax(config.GetThemeGMax())

	userGravity := config.ClampThemeShare(config.GetThemeDefault())
	if userID != uuid.Nil {
		g, err := r.userGravity(ctx, userID)
		if err != nil {
			return discovery.Weights{}, 0, 0, err
		}
		userGravity = g
	}

	// Personal takes the remainder rather than a fixed weight, so the two always sum to the
	// gravity share plus what is left of the unit range. That keeps the blend a PROPORTION at
	// every slider position -- SPEC §7.26's "weights that do not sum to one stay a proportion"
	// is the test for exactly this.
	weights := discovery.Weights{
		Gravity:  userGravity,
		Personal: 1 - userGravity,
	}.ClampGravity(gMax)

	return weights, userGravity, float64(gMax), nil
}

// ---------------------------------------------------------------- scoring

// score is the one place a candidate becomes a number. ExplainOne and Rank both go through it,
// so a labelled single result and a ranked list can never disagree about the same entity.
func (r *Recommender) score(entityType elo.EntityType, entityID uuid.UUID, weights discovery.Weights, themeVector theme.Vector, taste *elo.TasteVector, trust float64) Scored {
	gravityPull, personal, mesh := signalsFor(themeVector, taste, entityType, entityID)

	// PeerSimilarity is 0 and HONOURED rather than smoothed. An operator must be able to say
	// "no mesh" and a completely dissimilar peer must not contribute -- and the consequence is
	// that w_M currently contributes nothing at all, which is honest rather than hidden.
	// discovery.Weights' own doc comment records that the mesh term's inputs are the two
	// instance-side factors that are zero for every user until peering lands.
	gs := elo.Gravity(elo.GravityInput{
		LocalGravity:   gravityPull,
		PeerSimilarity: 0,
		PersonalTaste:  personal,
		TrustWeight:    trust,
	})

	return Scored{
		EntityID:    entityID,
		EntityType:  entityType,
		Score:       weights.Score(gs, personal, mesh),
		Explanation: weights.Explain(gs, personal, mesh),
		Factors: []Factor{
			{Term: TermGravity, Weight: weights.Gravity * unit(gravityPull), Raw: unit(gravityPull)},
			{Term: TermPersonal, Weight: weights.Personal * unit(personal), Raw: unit(personal)},
			{Term: TermMesh, Weight: weights.Mesh * unit(mesh), Raw: unit(mesh)},
		},
	}
}

// signalsFor returns (themePull, personalTaste, mesh) for one entity.
//
// Each is bounded to [0,1] HERE as well as inside elo.Gravity, because discovery.Weights.Score
// and Explain multiply these by the weights BEFORE Gravity sees them -- so an unbounded value
// would distort the blend's proportions even though the eventual product would clamp.
//
// The theme's pull is a direct lookup on the taste key. The theme vector maps taste keys to
// weights, so a candidate is pulled by however much the theme weighs the key identifying it.
// Absent theme or absent key means zero, which is a real state ("no instance opinion") rather
// than an error.
//
// The personal signal is ALSO a direct lookup, and that is a simplification worth stating rather
// than hiding: TasteVector is keyed per entity, so it records which entities a user likes, not a
// smooth preference over features. A candidate the user has never voted on therefore has no
// personal signal here -- it is zero, elo.Gravity substitutes the documented floor, and the
// explanation says "you have not rated anything yet". Turning that into real similarity is
// later work; faking it now would produce confident recommendations nothing supports.
func signalsFor(themeVector theme.Vector, taste *elo.TasteVector, entityType elo.EntityType, entityID uuid.UUID) (gravity, personal, mesh float64) {
	key := tasteKey(entityType, entityID)

	if w, ok := themeVector[key]; ok {
		gravity = unit(w)
	}
	if taste != nil {
		if w, ok := taste.Vector[key]; ok {
			personal = unit(w)
		}
	}
	return gravity, personal, 0
}

// tasteKey mirrors elo's unexported tasteKey, which builds the "<kind>:<entity uuid>" form the
// taste vector is keyed by.
//
// Duplicated rather than exported from elo because elo.tasteKey is deliberately unexported and
// its reasoning is about elo's own storage. Re-deriving it here would be a second definition, so
// instead this asserts agreement with elo's own form in the test -- which is the check that
// would catch them drifting. tasteKeyAgreementIsTested names that test.
func tasteKey(entityType elo.EntityType, entityID uuid.UUID) string {
	var kind string
	switch entityType {
	case elo.EntityPerformer:
		kind = elo.TasteKeyPerformer
	case elo.EntityScene:
		kind = elo.TasteKeyScene
	case elo.EntityStudio:
		kind = elo.TasteKeyStudio
	case elo.EntitySite:
		kind = elo.TasteKeySite
	case elo.EntityTag:
		kind = elo.TasteKeyTag
	case elo.EntityList:
		kind = elo.TasteKeyList
	case elo.EntityInstance:
		kind = elo.TasteKeyInstance
	default:
		// An unknown entity type gets no prefix rather than a guessed one. A wrong prefix would
		// silently read a DIFFERENT entity's weight -- "performer:<uuid>" for a studio is a
		// real performer -- which is a wrong recommendation rather than a missing one.
		return ""
	}
	if kind == "" || entityID == uuid.Nil {
		return ""
	}
	return kind + ":" + entityID.String()
}

// ---------------------------------------------------------------- dependencies

// themeVector reads the instance's current theme.
//
// A missing theme is NOT an error. A fresh instance has no taste to impose, and refusing to rank
// for that reason would mean discovery silently does not work on every new install. The absence
// becomes an empty vector, which contributes no pull and is fully labelled as such.
func (r *Recommender) themeVector(ctx context.Context) (theme.Vector, error) {
	if !r.theme.HasStore() {
		// No persistence means no current theme to read. Same degradation as "no theme set",
		// and the same reasoning: rank on personal taste alone rather than fail.
		return theme.Vector{}, nil
	}
	vector, err := r.theme.Store().CurrentTheme(ctx)
	if err != nil {
		return theme.Vector{}, nil
	}
	if vector == nil {
		return theme.Vector{}, nil
	}
	return vector, nil
}

// tasteVector reads a user's preference profile, or nil when they have none.
//
// nil means "no personal signal", and it is what lets the explanation say "you have not rated
// anything yet" rather than confidently serving three votes' worth of signal. The judgement about
// how many votes constitute a preference lives in elo, so the reading goes through
// Elo.TasteVectorFor rather than a second query here.
func (r *Recommender) tasteVector(ctx context.Context, userID uuid.UUID) (*elo.TasteVector, error) {
	if userID == uuid.Nil {
		return nil, nil
	}
	tv, err := r.elo.TasteVectorFor(ctx, userID)
	if err != nil {
		return nil, nil
	}
	if tv == nil || tv.VoteCount == 0 || len(tv.Vector) == 0 {
		return nil, nil
	}
	return tv, nil
}

// userGravity reads a user's slider, falling back to the configured resting position.
//
// The configured default rather than an error: a slider that cannot be read must not stop
// recommendations, and the default is the documented resting position.
func (r *Recommender) userGravity(ctx context.Context, userID uuid.UUID) (float64, error) {
	if !r.theme.HasStore() {
		return config.GetThemeDefault(), nil
	}
	g, err := r.theme.Store().Gravity(ctx, userID.String(), config.GetThemeDefault())
	if err != nil {
		return config.GetThemeDefault(), nil
	}
	return g, nil
}

// trustWeight reads a user's voter weight through elo.VoterWeight.
//
// The floor on any failure, and that is the SAME substitution elo.Gravity makes for a zero trust
// weight. Applying it here too means the blend's proportions match what the scorer used, so the
// explanation can never disagree with the score it is explaining. Trust gates content access, not
// discovery: an untrusted reader is down-weighted, never excluded.
func (r *Recommender) trustWeight(ctx context.Context, userID uuid.UUID) float64 {
	if userID == uuid.Nil {
		return elo.MinVoterWeight
	}
	// The READ is queries.GetVoterWeightInputs -- the same query Elo.Vote uses -- but the
	// COMPUTATION is elo.VoterWeight, which owns the rules behind level bands, the vanguard
	// multiplier and the contribution multiplier. Reading user_trust here and applying those
	// rules locally would be a second implementation of a judgement elo already makes, and the
	// two could drift.
	inputs, err := r.querier.GetVoterWeightInputs(ctx, userID)
	if err != nil {
		return elo.MinVoterWeight
	}
	return elo.VoterWeight(inputs.Level, inputs.IsVanguard, inputs.ContributionScore)
}

// unit bounds v to [0,1], failing NaN to 0.
//
// The same rule elo's clampRange uses, and for the same reason: NaN has no position on an
// interval and every comparison against it is false, so it would pass a naive bounds check and
// then propagate into a score where it silently wins or vanishes depending on what it multiplies.
func unit(v float64) float64 {
	switch {
	case v != v: // NaN
		return 0
	case v < 0:
		return 0
	case v > 1:
		return 1
	default:
		return v
	}
}
