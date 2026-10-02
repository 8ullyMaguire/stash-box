//go:build integration

package api_test

// The live alias-conflict warning (#90, SPEC §7.24.4).
//
// WHAT ALREADY EXISTED, and why this item is narrower than its name. `lint.DetectorAliasCollision`
// already finds two performers the search path cannot tell apart and emits a quest for a curator. That
// is the AFTER-the-fact half — it fires once the collision is in the data, and §7.24.4 covers quests,
// not inline warnings. This is the BEFORE half: an author is told at edit time, so a collision is not
// created for a curator to clean up afterwards.
//
// THE PROPERTIES, each a way the obvious implementation is wrong:
//
//  1. CASE-INSENSITIVE MATCHING. `performer_aliases` is unique on (performer_id, alias) and stored
//     CASE SENSITIVELY — no citext, no LOWER() index — while performer SEARCH is case-insensitive.
//     So `Jane Doe` and `jane doe` are two rows and one name to anybody looking a performer up. A
//     byte-comparison reports no collision on exactly the pairs a curator most needs to see.
//  2. THE NAME ROUTE ALSO MATCHES AN ALIAS. An author typing an existing performer's name into an
//     alias field has made the collision too, and that is the most common way one is created.
//  3. NO DUPLICATES. A performer matching on both routes comes back twice, and a warning listing
//     somebody twice reads as two separate problems.
//  4. NO ALIASES MEANS THE OLD BEHAVIOUR EXACTLY, which is what makes the feature additive.
//  5. ALIASES ALONE ARE ENOUGH TO ASK. An author adding a first alias to a brand-new performer has
//     supplied nothing else and still needs the warning — the case the item exists for.
//
// These drive the real GraphQL surface with `s.client.MustPost`, the same shape
// performer_edit_integration_test.go uses for `queryExistingPerformer`, rather than calling the service
// directly. The feature is a schema field plus a service union, and a service-level test would pass
// even if the field were never wired into the query.

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/models"
)

// aliasCheck asks the duplicate-check query about a set of aliases, and optionally a name, and returns
// the names of the performers it reports.
//
// BUILT WITH fmt.Sprintf RATHER THAN VARIABLES, because `MustPost` on this test client takes a query
// string and nothing else — every existing caller in this package does the same. Each value goes
// through %q, which renders a Go string literal; GraphQL string syntax agrees with Go on the escapes
// that matter, so a name containing a double quote cannot produce a malformed query.
//
// The name clause is OMITTED when no name is supplied, rather than sent as an empty string. That
// distinction is load-bearing: the name route compares against the submitted value, so an empty string
// would be a real (failing) comparison rather than an absent one, and the test would read as though the
// route had been exercised when it had not.
func aliasCheck(t *testing.T, s *testRunner, name *string, aliases []string) []string {
	t.Helper()

	aliasLiterals := make([]string, 0, len(aliases))
	for _, alias := range aliases {
		aliasLiterals = append(aliasLiterals, fmt.Sprintf("%q", alias))
	}
	aliasList := "[" + strings.Join(aliasLiterals, ", ") + "]"

	nameClause := ""
	if name != nil {
		nameClause = fmt.Sprintf("name: %q", *name)
	}

	query := fmt.Sprintf(`
		query AliasCheck {
			queryExistingPerformer(input: {
				%s
				urls: []
				aliases: %s
			}) {
				performers {
					name
				}
			}
		}
	`, nameClause, aliasList)

	var resp struct {
		QueryExistingPerformer struct {
			Performers []struct {
				Name string
			}
		}
	}

	s.client.MustPost(query, &resp)

	names := make([]string, 0, len(resp.QueryExistingPerformer.Performers))
	for _, performer := range resp.QueryExistingPerformer.Performers {
		names = append(names, performer.Name)
	}
	return names
}

// seedPerformerWithAlias creates a performer carrying one alias, and returns their canonical name.
//
// The alias is deliberately MIXED CASE, which is the realistic shape: aliases come from site metadata
// and arrive however the site wrote them. `performer_aliases` stores them verbatim.
func seedPerformerWithAlias(t *testing.T, s *testRunner, alias string) string {
	t.Helper()
	name := s.generatePerformerName()
	_, err := s.createTestPerformer(&models.PerformerCreateInput{
		Name:    name,
		Aliases: []string{alias},
	})
	require.NoError(t, err)
	return name
}

// hasName is named for what it does rather than called `contains`, because that identifier is already
// taken in this package — performer_edit_integration_test.go:20 has a `contains` over []uuid.UUID, and
// a same-named helper over []string would not compile.
func hasName(names []string, want string) bool {
	for _, name := range names {
		if name == want {
			return true
		}
	}
	return false
}

// PROPERTY 1, the case-insensitivity, asserted in every direction that matters. Each variant is its own
// assertion because a comparison that normalises only one side passes half of them.
func TestAliasConflictIsCaseInsensitive(t *testing.T) {
	s := asAdmin(t)
	stored := seedPerformerWithAlias(t, s, "JANE DOE")

	for _, submitted := range []string{
		"JANE DOE",    // identical
		"jane doe",    // all lower — the case a byte comparison misses
		"Jane Doe",    // the other realistic form
		"  jAnE dOe ", // padded and mixed: whitespace must not defeat it either
	} {
		found := aliasCheck(t, s, nil, []string{submitted})
		assert.True(t, hasName(found, stored),
			"alias %q must match the stored %q: the column is case-SENSITIVE but search is not, so a "+
				"byte comparison would miss exactly this", submitted, stored)
	}
}

// A genuinely different alias does NOT warn. A check that warned about everything would be as useless as
// one that warned about nothing.
func TestADifferentAliasDoesNotWarn(t *testing.T) {
	s := asAdmin(t)
	name := seedPerformerWithAlias(t, s, "Totally Different Name")

	found := aliasCheck(t, s, nil, []string{"Something Else Entirely", "And Another"})
	assert.False(t, hasName(found, name), "unrelated aliases must not produce a warning")
}

// A SUBSTRING DOES NOT MATCH. "Alex" is part of "Alexandra" but is not the same alias, and matching on
// containment would warn on every performer whose name happens to contain what was typed.
func TestAPartialAliasDoesNotWarn(t *testing.T) {
	s := asAdmin(t)
	name := seedPerformerWithAlias(t, s, "Alexandra")

	for _, submitted := range []string{"Alex", "Alexandra Smith", "andra"} {
		found := aliasCheck(t, s, nil, []string{submitted})
		assert.False(t, hasName(found, name),
			"%q is not the alias %q — matching on containment would warn on every performer whose "+
				"name contains what was typed", submitted, "Alexandra")
	}
}

// PROPERTY 2. An author who types an existing performer's CANONICAL name into an alias field has created
// the same ambiguity the alias column would, and that is the most common way a collision appears in
// practice.
func TestAnExistingNameMatchesAnAliasSubmission(t *testing.T) {
	s := asAdmin(t)

	// No aliases on the stored performer at all — the name alone IS the collision.
	name := s.generatePerformerName()
	_, err := s.createTestPerformer(&models.PerformerCreateInput{Name: name})
	require.NoError(t, err)

	found := aliasCheck(t, s, nil, []string{name})
	assert.True(t, hasName(found, name),
		"submitting an existing performer's name as an alias is the collision this item prevents")
}

// PROPERTY 3. A performer matching on BOTH routes is ONE warning. Listed twice it reads as two separate
// problems to whoever is reading the warning.
func TestAPerformerMatchingBothRoutesIsListedOnce(t *testing.T) {
	s := asAdmin(t)

	// The name matches the name route; the alias matches the alias route. Same performer, both ways.
	name := s.generatePerformerName()
	_, err := s.createTestPerformer(&models.PerformerCreateInput{
		Name:    name,
		Aliases: []string{name},
	})
	require.NoError(t, err)

	found := aliasCheck(t, s, &name, []string{name})

	occurrences := 0
	for _, reported := range found {
		if reported == name {
			occurrences++
		}
	}
	assert.Equal(t, 1, occurrences,
		"a performer matching on both name and alias is ONE warning; listing them twice reads as two "+
			"separate problems to whoever is reading it")
}

// PROPERTY 4, and the test that would fail if the alias route ran unconditionally. Without it, a client
// that does not know about this feature could start receiving performers nobody asked about.
func TestNoAliasesMeansTheOldBehaviourExactly(t *testing.T) {
	s := asAdmin(t)

	// An alias that WOULD match, so the test distinguishes "the route did not run" from "the route ran
	// and found nothing". The sentinel is a constant rather than a generated name because the generated
	// names are only unique per test runner, and the point is that nothing comes back at all.
	const sentinel = "alias-route-must-not-run-sentinel"
	name := seedPerformerWithAlias(t, s, sentinel)

	// A name matching nothing, no aliases supplied.
	found := aliasCheck(t, s, nil, nil)
	assert.Empty(t, found,
		"with no aliases the alias route must not run at all: a client that does not know about this "+
			"feature gets precisely the candidates it got before")
	assert.False(t, hasName(found, name),
		"the sentinel performer must not appear when no aliases were sent")

	// And the name route still works on its own, unchanged.
	found = aliasCheck(t, s, &name, nil)
	assert.True(t, hasName(found, name), "the name route is untouched")
}

// PROPERTY 5, and the case the item exists for: an author adding a first alias to a brand-new performer
// has supplied no name and no urls, and still needs the warning.
func TestAliasesAloneAreEnoughToAsk(t *testing.T) {
	s := asAdmin(t)
	name := seedPerformerWithAlias(t, s, "Solo Alias For 90")

	found := aliasCheck(t, s, nil, []string{"Solo Alias For 90"})
	assert.True(t, hasName(found, name),
		"aliases alone are enough to ask the question — that is the case #90 adds")
}

// An empty query still returns nothing rather than every performer. The existing guard's meaning is
// preserved: a caller with nothing to check is not asking for the whole table.
func TestAnEmptyQueryReturnsNothing(t *testing.T) {
	s := asAdmin(t)

	found := aliasCheck(t, s, nil, nil)
	assert.Empty(t, found, "a caller with nothing to check gets no candidates, not the whole table")
}

// An empty alias string is IGNORED rather than matching every performer. A form that submits a blank
// alias row means "no alias", and matching on an empty string would make every performer carrying a
// blank alias collide with every submission.
func TestAnEmptyAliasStringIsIgnored(t *testing.T) {
	s := asAdmin(t)

	// The stored performer carries a BLANK alias, which is what an empty form field becomes.
	name := s.generatePerformerName()
	_, err := s.createTestPerformer(&models.PerformerCreateInput{
		Name:    name,
		Aliases: []string{""},
	})
	require.NoError(t, err)

	found := aliasCheck(t, s, nil, []string{"", "   "})
	assert.False(t, hasName(found, name),
		"an empty or whitespace-only alias is not an alias; it must not match a performer whose own "+
			"stored alias is blank")
}

// A DELETED PERFORMER IS NOT A CONFLICT. A merged-away performer keeps its row, and warning an author
// about somebody who no longer exists teaches them nothing and pushes them towards a duplicate of a
// redirect.
//
// The delete is done in SQL because this test client has no performer-destroy helper, and
// `UPDATE ... SET deleted = true` is what the destroy path does — which the query itself relies on,
// filtering `p.deleted = false`.
func TestADeletedPerformerIsNotAConflict(t *testing.T) {
	s := asAdmin(t)
	name := seedPerformerWithAlias(t, s, "Ghost Alias 90")

	_, err := testutil.DB().Exec(context.Background(),
		`UPDATE performers SET deleted = true WHERE name = $1`, name)
	require.NoError(t, err)

	found := aliasCheck(t, s, nil, []string{"Ghost Alias 90"})
	assert.False(t, hasName(found, name),
		"a deleted performer is not a conflict: warning about somebody who no longer exists teaches "+
			"nothing and pushes the author towards a duplicate of a redirect")
}

// SEVERAL ALIASES AT ONCE, any of which colliding is enough. A form submits the whole alias list on
// every keystroke-debounce, so the common case is a batch, and a check that only looked at the first
// would be useless there.
func TestAnyAliasInABatchMatchingIsEnough(t *testing.T) {
	s := asAdmin(t)
	name := seedPerformerWithAlias(t, s, "Needle In A Batch")

	found := aliasCheck(t, s, nil, []string{"Unrelated One", "NEEDLE IN A BATCH", "Unrelated Two"})
	assert.True(t, hasName(found, name),
		"one colliding alias in a batch is enough to warn: a form submits the whole list at once, and "+
			"checking only the first would miss the collision entirely")
}
