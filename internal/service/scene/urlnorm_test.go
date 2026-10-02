//go:build integration

package scene_test

// URL normalisation for the pre-submit duplicate check (SPEC §7.26 phase B).
//
// The property under test is EQUALITY, so the tests are written as pairs: a URL and the same URL
// written differently, which must compare equal. Each such pair is a real duplicate the raw
// comparison misses — `FindSceneByURL` matches on `LOWER(SU.url) = LOWER($1)` today, so every one
// of these would report "no match" and the author would create the scene twice.

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/service/scene"
)

// ---- the pairs that must compare equal

func TestURLsThatAreTheSamePageCompareEqual(t *testing.T) {
	cases := []struct {
		name string
		a, b string
	}{
		// The scheme. The phase asks for http → https and CompareKey provides it, because a false
		// merge is the cheaper error: the author sees the warning and corrects it, whereas a
		// duplicate created is invisible until someone notices two rows.
		{"scheme", "http://example.com/page", "https://example.com/page"},

		// Tracking parameters. The reason a duplicate slips through today.
		{"utm source", "https://example.com/p?id=1", "https://example.com/p?id=1&utm_source=newsletter"},
		{"utm campaign", "https://example.com/p", "https://example.com/p?utm_medium=email&utm_campaign=x"},
		{"fbclid", "https://example.com/p", "https://example.com/p?fbclid=abc123"},
		{"gclid", "https://example.com/p", "https://example.com/p?gclid=abc123"},

		// A trailing slash on a non-root path.
		{"trailing slash", "https://example.com/tags/foo", "https://example.com/tags/foo/"},

		// Host case, which is case-insensitive.
		{"host case", "https://Example.COM/Page", "https://example.com/Page"},

		// A default port, which is not part of the address.
		{"default port", "https://example.com:443/p", "https://example.com/p"},

		// A fragment addresses a position within one document, so it is not part of the identity.
		{"fragment", "https://example.com/p#top", "https://example.com/p#bottom"},
		{"fragment against bare", "https://example.com/p#top", "https://example.com/p"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.True(t, scene.URLsEqual(tc.a, tc.b),
				"%q and %q address the same page, so a duplicate check must match them", tc.a, tc.b)
		})
	}
}

// ---- what must NOT be merged. This is the half that protects the feature from being a
// false-positive generator, and it matters more than the half above.

func TestURLsThatAreDifferentPagesDoNotCompareEqual(t *testing.T) {
	cases := []struct {
		name string
		a, b string
	}{
		// An unknown query parameter is very often the page's IDENTITY. Stripping it would merge
		// two genuinely different videos. This is why the tracker list is a known list and never
		// a pattern.
		{"id parameter", "https://site.com/watch?id=1", "https://site.com/watch?id=2"},
		{"version parameter", "https://site.com/a?v=1", "https://site.com/a?v=2"},

		// The path's case is significant on a case-sensitive server, so lowercasing it would be a
		// bug that looks like a feature.
		{"path case", "https://site.com/Page", "https://site.com/page"},

		// www is a real host difference, and hosts do serve different content on it.
		{"www", "https://www.example.com/p", "https://example.com/p"},

		// A different host, obviously.
		{"host", "https://a.com/p", "https://b.com/p"},

		// A fragment is NOT a different page: `#top` and `#bottom` address two positions in ONE
		// document, so treating them as distinct would report every anchor-linked submission as
		// new. My first version of this table listed it here, which contradicted the file comment
		// and the pinned-form test three lines below. The fragment cases that DO belong are in the
		// equality table; what must not merge is a fragment against a DIFFERENT path, which the
		// `path` and `host` rows already cover.
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.False(t, scene.URLsEqual(tc.a, tc.b),
				"%q and %q are different pages, so merging them would show a real scene as a "+
					"duplicate", tc.a, tc.b)
		})
	}
}

// Two URL-less scenes are not duplicates of one another. Getting this wrong makes the check fire
// on EVERY submission that has no URL, which is how a warning gets ignored.
func TestTwoEmptyURLsAreNotDuplicates(t *testing.T) {
	assert.False(t, scene.URLsEqual("", ""))
	assert.False(t, scene.URLsEqual("", "https://example.com/p"))
}

// ---- the order-stability property, and why it is not optional

// Go randomises map iteration, and `url.Values.Encode` derives its output from a map. So a
// normalisation built on Encode WITHOUT an explicit sort produces a different key for the same URL
// on roughly half of calls — and a duplicate check built on that fails INTERMITTENTLY, which reads
// as flakiness rather than as a bug and is the hardest kind of failure to trace.
//
// 200 iterations because one pass through a randomised map very often agrees with itself.
func TestNormalisationIsStableAcrossRepeatedCalls(t *testing.T) {
	const messy = "https://Example.com:443/tags/foo/?z=1&a=2&utm_source=x&m=3&fbclid=q"

	first := scene.NormaliseURL(messy)
	require.NotEmpty(t, first)
	for i := 0; i < 200; i++ {
		require.Equal(t, first, scene.NormaliseURL(messy),
			"the normalised form must not depend on Go's randomised map iteration")
	}

	// And the key too, since that is what the comparison actually uses.
	firstKey := scene.CompareKey(messy)
	for i := 0; i < 200; i++ {
		require.Equal(t, firstKey, scene.CompareKey(messy))
	}
}

// The exact normalised output, pinned. Every rule above is visible in one string, and a change to
// any of them shows up here rather than as a silent widening of what counts as a duplicate.
func TestTheNormalisedFormIsPinned(t *testing.T) {
	cases := []struct{ in, want string }{
		{"https://example.com/p", "https://example.com/p"},
		{"https://example.com/p/", "https://example.com/p"},
		// The root path keeps its slash: `/` and `` are both legitimately written either way.
		{"https://example.com/", "https://example.com/"},
		{"https://example.com/?utm_source=x", "https://example.com/"},
		{"HTTP://EXAMPLE.COM/Page", "http://example.com/Page"},
		{"https://example.com:443/p", "https://example.com/p"},
		{"https://example.com/p#frag", "https://example.com/p"},
		// Order is normalised, so a and z are emitted in sorted order.
		{"https://example.com/p?z=1&a=2", "https://example.com/p?a=2&z=1"},
		// An unknown parameter SURVIVES, with its position subject only to sorting.
		{"https://example.com/p?utm_source=x&id=9", "https://example.com/p?id=9"},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, scene.NormaliseURL(tc.in), "input %q", tc.in)
	}
}

// The scheme rule lives in CompareKey, not NormaliseURL, so the CALLER chooses. If it were baked
// into NormaliseURL then a stored-value comparison would silently start treating the two schemes
// as one resource.
func TestTheSchemeRuleLivesInTheKeyNotTheNormalForm(t *testing.T) {
	assert.Equal(t, "http://example.com/p", scene.NormaliseURL("http://example.com/p"),
		"NormaliseURL must not change the scheme")
	assert.Equal(t, "https://example.com/p", scene.CompareKey("http://example.com/p"),
		"CompareKey is where the looser scheme rule belongs")
}

// ---- the guard on the tracker list itself
//
// A pattern-based stripper ("anything with utm in it") misses the trackers that do not use the
// prefix and starts eating parameters that matter. So the test requires that an UNRECOGNISED
// parameter survives: the list cannot quietly become "strip everything", which would make every
// query-bearing URL equal to its bare path.
func TestAnUnrecognisedParameterSurvives(t *testing.T) {
	got := scene.NormaliseURL("https://example.com/p?utm_source=x&somethingelse=keepme")
	assert.Equal(t, "https://example.com/p?somethingelse=keepme", got,
		"only a KNOWN tracker is removed; an unrecognised parameter may be the page's identity")
}

// An empty or whitespace URL normalises to empty rather than to something comparable, so the
// check can tell "no URL" from "a URL".
func TestAnEmptyURLNormalisesToEmpty(t *testing.T) {
	assert.Equal(t, "", scene.NormaliseURL(""))
	assert.Equal(t, "", scene.NormaliseURL("   "))
}

// An unparseable URL is still returned in comparable form. The check is ADVISORY: a parse failure
// must not block a submission the author can otherwise save.
func TestAnUnparseableURLIsStillComparable(t *testing.T) {
	got := scene.NormaliseURL("http://[::bad")
	assert.NotEmpty(t, got, "an advisory check must not reject a URL it cannot parse")
}
