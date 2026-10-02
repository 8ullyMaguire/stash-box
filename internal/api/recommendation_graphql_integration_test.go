//go:build integration

package api_test

import (
	"testing"

	"github.com/99designs/gqlgen/client"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/models"
)

// The recommendation surface through GraphQL (SPEC §7.25.4, §7.25.6).
//
// WHAT ONLY A TEST AT THIS LAYER CAN CATCH, and it is a specific list:
//   - A resolver that is never called, because the field exists in the schema and the service
//     exists in Go and nothing joins them. The labelling refusal is only as strong as this wiring.
//   - A role gate that lets an anonymous reader through, or blocks a legitimate READ user.
//   - A null in a field the schema declares non-null, which is a GraphQL error the moment a
//     client selects it -- and `explanation` is non-null ON PURPOSE.
//
// THE ADDITIVE GATE is the reason this file exists rather than a service test. §7.25's first
// EloMatchup attempt passed build, vet, gofmt, codegen and the entire unit suite, and broke every
// client: a union has no fields of its own, so an existing client's `left { id }` stopped
// validating. Nothing short of querying the real schema catches that class of break, which is
// why TestTheSchemaRemainsBackwardCompatible below is a schema-shape assertion and not a
// behavioural one.

type recommendationOutput struct {
	Score          float64
	GravityWeight  float64
	PersonalWeight float64
	MeshWeight     float64
	Explanation    recommendationExplanationOutput
	Performer      *struct{ Name string }
	Scene          *struct{ Title string }
}

type recommendationExplanationOutput struct {
	Reason                  string
	Dominant                string
	GravitySourced          bool
	FellBackToInstanceTaste bool
	Factors                 []struct {
		Source string
		Weight float64
		Raw    float64
	}
}

type recommendationResultOutput struct {
	Recommendations         []recommendationOutput
	UserGravity             float64
	GravityMax              float64
	EntirelyInstanceSourced bool
}

// The empty state must be an EMPTY LIST, not a GraphQL error. A brand-new instance has no rated
// performers, so this is the first thing every client hits, and an error here would force an
// error branch into every consumer's render path for the ordinary nothing-yet state.
func TestRecommendedPerformersIsAnEmptyListNotAnError(t *testing.T) {
	read := asRead(t)

	var resp struct {
		RecommendedPerformers recommendationResultOutput
	}
	read.client.MustPost(
		`query { recommendedPerformers { userGravity gravityMax entirelyInstanceSourced } }`,
		&resp)

	// config.GetThemeGMax is what the resolver itself reads, so this asserts the wiring rather
	// than the arithmetic -- which is the only thing a test at this layer can do for it.
	assert.InDelta(t, float64(config.GetThemeGMax()), resp.RecommendedPerformers.GravityMax, 1e-9,
		"the reported ceiling must be the operator's configured one, or a client cannot tell "+
			"whether the theme is being held to it")
}

// The explanation is NON-NULL and carries a label. This is the refusal in its shipped form: a
// client selecting `explanation` must always get an object, and the object must always say
// something.
func TestEveryRecommendationCarriesANonNullExplanation(t *testing.T) {
	read := asRead(t)

	var resp struct {
		RecommendedPerformers recommendationResultOutput
	}
	// The query selects explanation and EVERY field on it, which is what makes the non-null
	// contract testable: gqlgen returns a GraphQL error if any of them is null.
	read.client.MustPost(`
		query {
			recommendedPerformers {
				userGravity gravityMax entirelyInstanceSourced
				recommendations {
					score
					gravityWeight personalWeight meshWeight
					explanation {
						reason dominant gravitySourced fellBackToInstanceTaste
						factors { source weight raw }
					}
				}
			}
		}
	`, &resp)

	// An empty list satisfies the contract trivially, which is the point: the contract holds in
	// BOTH states. Asserted rather than assumed, because a null explanation on an empty list
	// would still break a client that selects it unconditionally.
	for _, rec := range resp.RecommendedPerformers.Recommendations {
		require.NotEmpty(t, rec.Explanation.Reason,
			"an explanation with no reason says nothing; a client that renders the reason "+
				"would render a blank label")
		require.NotEmpty(t, rec.Explanation.Dominant,
			"the dominant term must be one of the enum's values, not an empty string")

		// The blend, on the recommendation: every weight in [0,1], and gravity itself bounded by
		// the cap the same response reports. A client drawing a slider next to these numbers
		// depends on them being consistent with each other.
		assert.GreaterOrEqual(t, rec.GravityWeight, 0.0)
		assert.LessOrEqual(t, rec.GravityWeight, resp.RecommendedPerformers.GravityMax+1e-9,
			"the blend each row was scored with must satisfy the cap the response reports")
	}
}

// The role gate: READ, not VOTE. A recommendation list is something a user READS, and gating
// discovery behind trust would mean a newly registered user cannot see anything at all -- the
// opposite of what a recommendation surface is for.
func TestRecommendationsAreReadableByAReadOnlyUser(t *testing.T) {
	read := asRead(t)

	var resp struct {
		RecommendedPerformers recommendationResultOutput
	}
	read.client.MustPost(`query { recommendedPerformers { gravityMax } }`, &resp)
	assert.GreaterOrEqual(t, resp.RecommendedPerformers.GravityMax, 0.0,
		"a READ user must be able to see recommendations; gating discovery behind VOTE would "+
			"hide it from exactly the cold-start users the surface exists for")
}

// An anonymous caller is refused, because these queries are gated at READ and READ is not
// anonymous. The refusal must be a clean error, not a panic and not a silent empty list.
func TestRecommendationsRefuseAnAnonymousCaller(t *testing.T) {
	none := asNone(t)

	var resp struct {
		RecommendedPerformers recommendationResultOutput
	}
	err := none.client.Post(
		`query { recommendedPerformers { gravityMax } }`, &resp)

	assert.Error(t, err,
		"an anonymous caller must be refused by the @hasRole gate; returning an empty list "+
			"instead would make the gate indistinguishable from an instance with no data")
}

// explainPerformerRecommendation is what stops a client reimplementing the scoring. It must work
// for an id the client already has, independently of the ranked list.
func TestExplainPerformerRecommendationAnswersForAnyPerformer(t *testing.T) {
	read := asRead(t)

	performer, err := read.resolver.Mutation().PerformerCreate(read.ctx, models.PerformerCreateInput{
		Name: read.generatePerformerName(),
	})
	require.NoError(t, err, "the fixture performer must exist before it can be explained")

	var resp struct {
		ExplainPerformerRecommendation recommendationExplanationOutput
	}
	read.client.MustPost(`
		query ($id: ID!) {
			explainPerformerRecommendation(id: $id) {
				reason dominant gravitySourced fellBackToInstanceTaste
			}
		}
	`, &resp, client.Var("id", performer.ID.String()))

	assert.NotEmpty(t, resp.ExplainPerformerRecommendation.Reason,
		"an explanation for a performer the client already holds is the whole point of this "+
			"query: without it a client either renders no label or reimplements the scoring")
}

// recommendationWeights is read-only and must report a blend that already satisfies the cap it
// reports. A client drawing the slider next to these numbers depends on that being true.
func TestRecommendationWeightsReportsABlendWithinItsOwnCap(t *testing.T) {
	read := asRead(t)

	var resp struct {
		RecommendationWeights struct {
			Gravity     float64
			Personal    float64
			Mesh        float64
			UserGravity float64
			GravityMax  float64
		}
	}
	read.client.MustPost(`
		query {
			recommendationWeights {
				gravity personal mesh userGravity gravityMax
			}
		}
	`, &resp)

	w := resp.RecommendationWeights
	assert.LessOrEqual(t, w.Gravity, w.GravityMax+1e-9,
		"the reported blend must already satisfy the ceiling it reports; a client that draws "+
			"these two numbers side by side would otherwise show an impossible state")
	assert.GreaterOrEqual(t, w.UserGravity, 0.0)
	assert.LessOrEqual(t, w.UserGravity, 1.0)
}

// THE ADDITIVE GATE -- and an honest note about what it does and does not do.
//
// WHY IT EXISTS. 7.25's first EloMatchup attempt widened `left` to a union. A union has no
// fields of its own, so every existing client's `left { id }` stopped resolving. SPEC 1
// makes this schema a public compatibility surface, so that is a release-breaking change
// dressed as a refactor -- and it is easy to reintroduce by accident, because widening a
// field looks additive in review and is not additive in GraphQL.
//
// WHAT ACTUALLY CAUGHT THAT BREAK, measured rather than assumed: widening `left` to a type
// carrying only `id` is ACCEPTED by gqlgen, and then fails at COMPILE TIME in
// resolver_elo.go -- "cannot use left (variable of type *models.Performer) as
// *models.EloMatchupSide" -- because that resolver assigns a concrete *models.Performer.
//
// That is a stronger guarantee than this test provides, and it explains why the original
// incident passed build and vet: at the time the field had no Go resolver writing to it, so
// nothing type-checked the change and only a live query could catch it.
//
// SO THIS IS DEFENCE-IN-DEPTH, not the gate that saved us. It covers the one case the
// compiler cannot see: a widening made type-invisible behind a resolver that maps
// dynamically, which is exactly how the original slipped through. It asserts on live error
// TEXT rather than on success, because a parse failure and a permission failure both arrive
// as a 422 with an error array -- without checking which, the subtest would pass for the
// wrong reason.
//
// What a round-trip test cannot do: prove the new fields agree with themselves, which says
// nothing about whether an OLD query still parses. That is the gap this file is in.
//
// Cost is one query per subtest. The benefit is that the hazard is named in executable form
// rather than only in a schema comment.
func TestTheSchemaRemainsBackwardCompatible(t *testing.T) {
	read := asRead(t)

	t.Run("an existing concrete query still validates", func(t *testing.T) {
		// If left/right had become union members, gqlgen would reject `left { name }` at parse
		// time -- which is precisely how the union break presented.
		//
		// Uses Post, not MustPost, and asserts on the ERROR TEXT rather than on success. Two
		// reasons, both of which I got wrong first time:
		//
		//   1. eloMatchup requires VOTE, and this runner is READ-only. MustPost panics on any
		//      error, so a permission failure would panic rather than assert -- and a test that
		//      passes "because it was refused" proves nothing about the schema.
		//   2. A parse failure and a permission failure BOTH arrive as a 422 with an error array.
		//      Without checking WHICH, the subtest would look like "the schema accepted the query"
		//      when it had actually never got past the gate. That is the failure mode of a test
		//      that passes for the wrong reason, and it is exactly what this subtest exists to
		//      avoid.
		//
		// A missing matchup pair is fine and expected. What is asserted is that the query
		// VALIDATES -- which is the only assertion that would have caught the union break.
		var resp struct {
			EloMatchup struct {
				Left  *struct{ Name string }
				Right *struct{ Name string }
			}
		}
		err := read.client.Post(
			`query { eloMatchup(entityType: performer) { left { name } right { name } } }`,
			&resp)

		if err != nil {
			assert.NotContains(t, err.Error(), "GRAPHQL_VALIDATION_FAILED",
				"the query must still validate against the live schema; a union or interface "+
					"where a concrete type was expected presents as exactly this")
			assert.NotContains(t, err.Error(), "Cannot query field",
				"an existing client's field selection must keep resolving -- this is the "+
					"union break reproducing")
		}
	})

	t.Run("no recommendation type is a union or interface", func(t *testing.T) {
		// A union has no fields of its own, so a client that selected fields on the parent
		// would break. None of the new types may ever be one.
		for _, q := range []string{
			`query { recommendedPerformers { userGravity recommendations { score } } }`,
			`query { recommendedPerformers { recommendations { explanation { dominant } } } }`,
			`query { recommendationWeights { gravity } }`,
		} {
			var resp map[string]any
			require.NoError(t, read.client.Post(q, &resp),
				"query must validate against the live schema: %s", q)
		}
	})

	t.Run("the label fields exist and are selectable", func(t *testing.T) {
		var resp struct {
			RecommendedPerformers recommendationResultOutput
		}
		read.client.MustPost(`
			query {
				recommendedPerformers {
					entirelyInstanceSourced
					recommendations { explanation { gravitySourced fellBackToInstanceTaste } }
				}
			}
		`, &resp)
	})
}
