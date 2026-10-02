//go:build integration

package scene_test

// The URL route of the pre-submit duplicate check, end to end.
//
// `urlnorm_test.go` proves the NORMALISATION rules and `urlnorm_agreement_test.go` proves Go and SQL
// agree. Neither proves the check WORKS: that a page stored one way is found when it is submitted
// another way. That is what this file is for, and it is the only one of the three that would notice
// if the query compared the wrong column.

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
)

// seedSiteAndURL writes a real site and a real scene_urls row, because both have foreign keys and a
// duplicate check seeded against phantom ids tests nothing -- Postgres correctly refuses.
func seedSiteAndURL(t *testing.T, rawURL string) (sceneID uuid.UUID, sceneTitle string) {
	t.Helper()
	ctx := context.Background()

	siteID := uuid.Must(uuid.NewV7())
	// `valid_types` is NOT NULL with no default, and its CHECK is
	// `valid_types <@ ARRAY['SCENE','PERFORMER','STUDIO']` -- UPPERCASE. Both facts were read from
	// the live schema (information_schema for the first, pg_get_constraintdef for the second)
	// rather than guessed: a lowercase "scene" fails the CHECK and the error names a constraint
	// rather than the value that is wrong, which is a slow way to learn an enum.
	//
	// `name` and `url` are UNIQUE, and both are derived from a fresh id rather than from the test's
	// input. My first version passed the raw url, so the tests in this file collided with each
	// other's site rows: each one passed alone and the package failed as a whole, which reads like a
	// real failure and is not one. Seeding on the id means a test cannot be affected by which other
	// tests ran, which is the property a test needs anyway.
	_, err := testutil.DB().Exec(ctx,
		`INSERT INTO sites (id, name, url, valid_types, created_at, updated_at)
		 VALUES ($1, $2, $3, $4, NOW(), NOW())`,
		siteID, "Test Site "+siteID.String(), "https://site-"+siteID.String()+".example/"+rawURL,
		[]string{"SCENE"})
	require.NoError(t, err)

	// A UNIQUE title per test. The tests in this file share one database, so asserting on a fixed
	// title makes a negative test ambiguous: `NotContains` can be satisfied by ANOTHER test's row
	// rather than by this test's absence, and the positive tests are seeding exactly those rows. My
	// first version used one constant title and the negative cases failed for that reason alone.
	sceneID = uuid.Must(uuid.NewV7())
	sceneTitle = "Seeded " + sceneID.String()
	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO scenes (id, title, created_at, updated_at) VALUES ($1, $2, NOW(), NOW())`,
		sceneID, sceneTitle)
	require.NoError(t, err)

	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO scene_urls (scene_id, url, site_id) VALUES ($1, $2, $3)`, sceneID, rawURL, siteID)
	require.NoError(t, err)
	return sceneID, sceneTitle
}

// findByURL runs the check the way a caller does.
func findByURL(t *testing.T, rawURL string) []string {
	t.Helper()
	db := testutil.DB()
	require.NotNil(t, db, "testutil.DB() is nil: this test must run under TestWithDatabase")

	found, err := testutil.Factory().Scene().FindByURL(context.Background(), rawURL, 10)
	require.NoError(t, err)

	titles := make([]string, 0, len(found))
	for _, s := range found {
		if s.Title != nil {
			titles = append(titles, *s.Title)
		}
	}
	return titles
}

// findByURLContains reports whether the check found a SPECIFIC scene, by id.
//
// Used by every test. Asserting on a title alone is ambiguous in a shared database, and asserting
// with Contains/NotContains on a list has the same problem one level up: a negative test passes for
// the wrong reason. Comparing ids is exact.
func findByURLContains(t *testing.T, rawURL string, sceneID uuid.UUID) bool {
	t.Helper()
	db := testutil.DB()
	require.NotNil(t, db, "testutil.DB() is nil: this test must run under TestWithDatabase")

	found, err := testutil.Factory().Scene().FindByURL(context.Background(), rawURL, 50)
	require.NoError(t, err)
	for _, s := range found {
		if s.ID == sceneID {
			return true
		}
	}
	return false
}

// THE CASE THAT MATTERS MOST: a page stored WITH a tracking parameter, submitted WITHOUT one.
//
// This is the legacy-row case. The stored value was written years ago with whatever the submitter
// had; normalising only the incoming url would stop it matching, so the check would go silent on
// exactly the rows most likely to be duplicates.
func TestAStoredURLWithATrackerIsFoundWhenSubmittedClean(t *testing.T) {
	id, _ := seedSiteAndURL(t, "https://example.com/title?utm_source=newsletter")

	assert.True(t, findByURLContains(t, "https://example.com/title", id),
		"a page stored with a tracking parameter must still match when submitted clean")
}

// And the reverse: a clean stored row, a tracker-laden submission.
func TestACleanStoredURLIsFoundWhenSubmittedWithATracker(t *testing.T) {
	id, _ := seedSiteAndURL(t, "https://example.com/gallery")

	assert.True(t, findByURLContains(t, "https://example.com/gallery?fbclid=abc123", id),
		"a clean stored row must match a submission carrying a tracker")
}

// A trailing slash, either way round.
func TestATrailingSlashDoesNotHideAMatch(t *testing.T) {
	id, _ := seedSiteAndURL(t, "https://example.com/tags/foo/")

	assert.True(t, findByURLContains(t, "https://example.com/tags/foo", id),
		"a trailing slash is the most common accidental difference between two submissions")
}

// Query-parameter order, which the agreement test found the two implementations disagreeing on.
func TestQueryParameterOrderDoesNotHideAMatch(t *testing.T) {
	id, _ := seedSiteAndURL(t, "https://example.com/watch?a=1&b=2")

	assert.True(t, findByURLContains(t, "https://example.com/watch?b=2&a=1", id),
		"?a=1&b=2 and ?b=2&a=1 are the same query")
}

// Host case, which is case-insensitive.
func TestHostCaseDoesNotHideAMatch(t *testing.T) {
	id, _ := seedSiteAndURL(t, "https://Example.COM/Title")

	assert.True(t, findByURLContains(t, "https://example.com/Title", id),
		"a host is case-insensitive, so the two forms are the same page")
}

// ---- what must NOT match. The half that keeps the check from becoming noise.

// An unrecognised query parameter is very often the page's IDENTITY, so stripping it would merge
// two genuinely different videos.
func TestADifferentPageParameterIsNotAMatch(t *testing.T) {
	id, _ := seedSiteAndURL(t, "https://example.com/watch?id=1")

	assert.False(t, findByURLContains(t, "https://example.com/watch?id=2", id),
		"two different videos are not the same page")
}

// A different path.
func TestADifferentPathIsNotAMatch(t *testing.T) {
	id, _ := seedSiteAndURL(t, "https://example.com/title")

	assert.False(t, findByURLContains(t, "https://example.com/gallery", id),
		"a different path is a different page")
}

// The SCHEME. `normalize_url` preserves it on both sides, so http and https do NOT match here, and
// that is deliberate: a missed merge is a duplicate row somebody notices, a false merge shows a real
// scene as a duplicate and the author may merge two things.
//
// This PINS the safe behaviour so that widening it is a deliberate, visible change rather than an
// accident. `FindByURL`'s comment says it is a one-word change; this is what that would break, and
// whoever makes it has to update this test and say why the trade is now worth it.
func TestTheSchemeIsPreservedSoHttpAndHttpsAreNotYetAMatch(t *testing.T) {
	id, _ := seedSiteAndURL(t, "https://example.com/scheme-probe")

	assert.False(t, findByURLContains(t, "http://example.com/scheme-probe", id),
		"the scheme is preserved on both sides; matching across schemes is a deliberate future change")
}

// An empty url must match nothing. `NormaliseURL("")` is "", and `FindByURL` returns early rather
// than sending "" to a predicate where it could match any stored row that also normalised to "".
func TestAnEmptyURLMatchesNothing(t *testing.T) {
	id, _ := seedSiteAndURL(t, "https://example.com/empty-probe")

	assert.False(t, findByURLContains(t, "", id), "an empty url is not a lookup key")
	assert.False(t, findByURLContains(t, "   ", id), "a whitespace url is not a lookup key either")
}
