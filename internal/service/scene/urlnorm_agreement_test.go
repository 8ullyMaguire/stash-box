//go:build integration

package scene_test

// The SQL and Go implementations of URL normalisation must agree.
//
// Migration 115 introduces `normalize_url(TEXT)`, a GENERATED column
// `scene_urls.normalized_url`, and `internal/service/scene/urlnorm.go` holds `NormaliseURL` in Go.
// Two implementations of one rule is a real cost, accepted for a measured reason -- the stored side
// lives in a column and cannot be normalised from Go without a table scan, and migration 49's
// `LOWER(url)` index is what keeps the check cheap.
//
// So this test is the ONLY thing making that acceptable. If the two drift, this fails. It must stay
// in the suite, and it must be the FIRST place anyone looks when a duplicate check misses a match it
// should have caught.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/service/scene"
)

// testutilDB is the same nil guard the other tests in this package use: TestMain for the package
// lives in title_overflow_integration_test.go, and without this the failure is "relation does not
// exist" rather than "the harness is wrong".
func testutilDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	db := testutil.DB()
	require.NotNil(t, db, "testutil.DB() is nil: this test must run under TestWithDatabase")
	return db
}

// The same table of URLs the Go tests use, plus the cases that actually broke the SQL version.
//
// The failures are the reason several rows are here. The nested-regexp version ate every path
// (`https://example.com/p` -> `https://example.com`), turned `:443` into `443` glued to the host,
// and collapsed `&` into `?` so `?z=1&a=2` became `?z=1?a=2`. Every one of those produced a
// plausible-looking string, which is why a table of inputs is worth more here than a summary.
var agreementCases = []struct{ name, url string }{
	{"plain", "https://example.com/p"},
	{"trailing slash", "https://example.com/tags/foo/"},
	{"no trailing slash", "https://example.com/tags/foo"},
	{"root path", "https://example.com/"},
	{"root no slash", "https://example.com"},
	{"root with tracker", "https://example.com/?utm_source=x"},
	{"host case", "HTTP://EXAMPLE.COM/Page"},
	{"default port 443", "https://example.com:443/p"},
	{"default port 80", "http://example.com:80/p"},
	{"non default port", "https://example.com:8080/p"},
	{"fragment", "https://example.com/p#frag"},
	{"query order", "https://example.com/p?z=1&a=2"},
	{"tracker then real param", "https://example.com/p?utm_source=x&id=9"},
	{"two trackers and a real param", "https://example.com/p?utm_source=x&fbclid=q&keepme=1"},
	{"tracker between two real params", "https://example.com/p?utm_source=a&id=9&utm_medium=b"},
	{"tracker first of two", "https://example.com/p?utm_medium=b&id=9"},
	{"real params only", "https://site.com/watch?id=1"},
	{"different real params", "https://site.com/watch?id=2"},
	{"trailing slash and query", "https://example.com/tags/foo/?id=9"},
	{"no scheme", "example.com/p"},
	{"deep path", "https://example.com/a/b/c/d"},
	{"deep path trailing slash", "https://example.com/a/b/c/d/"},
	{"hyphen in host", "https://my-site.example.co.uk/p"},
	{"port and query", "https://example.com:443/p?id=9"},
	{"underscore tracker", "https://example.com/p?_=12345"},
	{"mc_eid tracker", "https://example.com/p?mc_eid=xyz&id=9"},
}

// The agreement that matters most: two forms of one page must produce the SAME normalised value in
// both implementations, because that is what the duplicate check compares.
var equivalencePairs = []struct{ name, a, b string }{
	{"trailing slash", "https://example.com/tags/foo", "https://example.com/tags/foo/"},
	{"utm", "https://example.com/p?id=9", "https://example.com/p?id=9&utm_source=news"},
	{"fbclid", "https://example.com/p?id=9", "https://example.com/p?id=9&fbclid=abc"},
	{"host case", "https://Example.com/p", "https://example.com/p"},
	{"fragment", "https://example.com/p#top", "https://example.com/p"},
	{"default port", "https://example.com:443/p", "https://example.com/p"},
	{"tracker between params", "https://example.com/p?a=1&b=2", "https://example.com/p?a=1&utm_source=x&b=2"},
}

func TestNormalizedURLColumnAgreesWithTheGoImplementation(t *testing.T) {
	db := testutilDB(t)

	for _, tc := range agreementCases {
		t.Run(tc.name, func(t *testing.T) {
			var got *string
			err := db.QueryRow(context.Background(),
				`SELECT normalize_url($1)`, tc.url).Scan(&got)
			require.NoError(t, err, "normalize_url(%q) must not error", tc.url)

			require.NotNil(t, got, "normalize_url(%q) returned NULL; the url would be destroyed", tc.url)

			want := scene.NormaliseURL(tc.url)
			assert.Equal(t, want, *got,
				"normalize_url(%q) and NormaliseURL(%q) disagree -- the SQL and Go implementations "+
					"have drifted, and one of them is wrong", tc.url, tc.url)
		})
	}
}

func TestEquivalentURLsNormaliseIdenticallyInSQL(t *testing.T) {
	db := testutilDB(t)

	for _, tc := range equivalencePairs {
		t.Run(tc.name, func(t *testing.T) {
			var a, b *string
			require.NoError(t, db.QueryRow(context.Background(),
				`SELECT normalize_url($1)`, tc.a).Scan(&a))
			require.NoError(t, db.QueryRow(context.Background(),
				`SELECT normalize_url($1)`, tc.b).Scan(&b))

			require.NotNil(t, a)
			require.NotNil(t, b)
			assert.Equal(t, *a, *b,
				"%q and %q are the same page, so the stored comparable form must be identical", tc.a, tc.b)
		})
	}
}

// The unrecognised-parameter rule, asserted in SQL rather than only in Go, because this is the rule
// most likely to be "fixed" by someone adding a pattern -- and the fix looks like an improvement
// while it merges every query-bearing URL with its bare path.
func TestSQLNormalisationKeepsAnUnrecognisedParameter(t *testing.T) {
	db := testutilDB(t)

	var got *string
	require.NoError(t, db.QueryRow(context.Background(),
		`SELECT normalize_url($1)`,
		"https://example.com/p?utm_source=x&somethingelse=keepme").Scan(&got))
	require.NotNil(t, got)
	assert.Equal(t, "https://example.com/p?somethingelse=keepme", *got,
		"only a KNOWN tracker is removed; an unrecognised parameter may be the page's identity")
}
