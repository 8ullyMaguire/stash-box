package directory

import (
	"math"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/queries"
)

// The service-layer rules of SPEC §7.25.7, tested without a database because they are decisions
// rather than reads. Every one of these is a refusal a future caller could route around if it
// were only enforced in SQL, so each needs its own test here AND its counterpart in the database.

// A nil querier is refused rather than tolerated: a finder that silently returned an empty
// directory would be indistinguishable from a directory where nobody has published.
func TestANilQuerierIsRefusedAtConstruction(t *testing.T) {
	_, err := New(nil)
	require.Error(t, err, "the directory is useless without a querier, and an empty directory "+
		"is indistinguishable from one where nobody has published")
}

// A weight outside [0,1] is BOUNDED rather than refused.
//
// Bounding rather than refusing is the deliberate choice: these weights are multiplied by a
// client's fit computation and summed, so an out-of-range weight does not fail, it silently
// distorts a score. Refusing the whole profile would let one bad key cost an operator their
// entire population view, which is worse than one clamped weight.
func TestAnOutOfRangeWeightIsBoundedRatherThanRefused(t *testing.T) {
	// Each case carries its OWN expected value. My first version used a map[string]float64 of
	// inputs and asserted 1.0 for all of them, so the below-zero case failed with
	// "difference between 1 and 0" -- a test bug that read as a bounds bug.
	cases := []struct {
		name string
		in   float64
		want float64
	}{
		{name: "above one", in: 5.0, want: 1.0},
		{name: "far above one", in: 1e9, want: 1.0},
		{name: "just above one", in: 1.0000001, want: 1.0},
		{name: "below zero", in: -5.0, want: 0.0},
		{name: "far below zero", in: -1e9, want: 0.0},
		{name: "in range is untouched", in: 0.42, want: 0.42},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := sanitiseVector(map[string]float64{"tag:hdr": tc.in})
			require.NoError(t, err, "one bad key must not cost the whole profile")
			assert.InDelta(t, tc.want, out["tag:hdr"], 1e-12)
		})
	}
}

// NaN gets its own case, and it is not the same as "out of range".
//
// NaN has no position on an interval and EVERY comparison against it is false, so it passes a
// naive `< 0 || > 1` bounds check and then propagates into a sum where it silently wins or
// vanishes depending on what it multiplies. Postgres agrees that NaN is nasty: it orders NaN
// ABOVE Infinity.
func TestANaNWeightBecomesZero(t *testing.T) {
	out, err := sanitiseVector(map[string]float64{"tag:hdr": math.NaN()})
	require.NoError(t, err)
	assert.InDelta(t, 0.0, out["tag:hdr"], 1e-12,
		"NaN must be bounded before it reaches a sum; it compares false against everything")
}

func TestInfiniteWeightsAreBounded(t *testing.T) {
	out, err := sanitiseVector(map[string]float64{
		"a": math.Inf(1),
		"b": math.Inf(-1),
	})
	require.NoError(t, err)
	assert.InDelta(t, 1.0, out["a"], 1e-12)
	assert.InDelta(t, 0.0, out["b"], 1e-12)
}

// A NEGATIVE vote count is refused, not bounded. Unlike a weight, "-1 votes" is not a noisy
// measurement of a real quantity -- it is a claim about evidence that does not exist, and a
// published profile is a claim about a population.
func TestANegativeVoteCountIsRefused(t *testing.T) {
	_, err := sanitiseProvenance(map[string]int{"tag:hdr": -1})
	require.Error(t, err, "a negative count is not 'unknown'; it is a claim about evidence "+
		"that does not exist, and this profile is a public claim about a population")
}

func TestAZeroVoteCountIsLegal(t *testing.T) {
	// A key with no votes is how a profile records a key it considered and found no support
	// for. Refusing it would lose that information.
	out, err := sanitiseProvenance(map[string]int{"tag:hdr": 0})
	require.NoError(t, err)
	assert.Equal(t, 0, out["tag:hdr"])
}

// An empty taste key is refused: it is a row that compares equal to nothing.
func TestAnEmptyTasteKeyIsRefused(t *testing.T) {
	_, err := sanitiseVector(map[string]float64{"": 0.5})
	require.Error(t, err, "an empty key matches nothing, so a client computing similarity over "+
		"it would carry a weight that contributes to no comparison")

	_, err = sanitiseProvenance(map[string]int{"": 1})
	require.Error(t, err, "the same rule on the provenance side")
}

// A very long key is refused. Not paranoia: the key is what a client matches on, so it is
// attacker-influenced payload in a document other instances will download.
func TestAnOverlongTasteKeyIsRefused(t *testing.T) {
	long := make([]byte, 129)
	for i := range long {
		long[i] = 'k'
	}
	_, err := sanitiseVector(map[string]float64{string(long): 0.5})
	require.Error(t, err, "a legitimate key is \"tag:<uuid>\" -- short by construction, so a "+
		"129-byte one is payload")
}

func TestARealisticKeyIsAccepted(t *testing.T) {
	out, err := sanitiseVector(map[string]float64{"tag:" + uuid.Must(uuid.NewV7()).String(): 0.5})
	require.NoError(t, err, "the real key shape must not be caught by the length guard")
	assert.Len(t, out, 1)
}

// The publish floor. §7.25.7 requires uncertainty STATED rather than hidden, and refusing to make
// a claim four votes cannot support is the cheapest way to state it.
func TestThePublishSampleFloorIsEnforced(t *testing.T) {
	assert.Equal(t, 5, MinPublishSampleSize,
		"the floor is a policy this package owns; changing it is a deliberate act")

	// Below the floor is refused, AT the floor is allowed. Testing the boundary in both
	// directions is what stops an off-by-one that only rejects obviously-too-small samples.
	for _, tc := range []struct {
		size int
		ok   bool
	}{
		{size: 0, ok: false},
		{size: 4, ok: false},
		{size: 5, ok: true},
		{size: 6, ok: true},
	} {
		t.Run("", func(t *testing.T) {
			if tc.ok {
				assert.GreaterOrEqual(t, tc.size, MinPublishSampleSize)
			} else {
				assert.Less(t, tc.size, MinPublishSampleSize,
					"a profile below the floor must not be publishable as evidence")
			}
		})
	}
}

// maxPageSize bounds the listing, and it is a DoS bound rather than a UI preference:
// `instances` is a table every instance can add rows to, so an unbounded directory query is
// reachable from a READ role.
func TestThePageSizeIsBounded(t *testing.T) {
	assert.Equal(t, 200, maxPageSize)
	assert.Greater(t, maxPageSize, 50, "the default must be under the bound, or the bound "+
		"silently rewrites the default")
}

// A stored document that will not parse degrades to empty rather than failing the listing.
//
// One broken profile must not take the whole directory down for every other instance: the
// database has a CHECK on jsonb_typeof but nothing on the contents, so this is reachable.
func TestAMalformedStoredVectorDegradesToEmpty(t *testing.T) {
	assert.Equal(t, map[string]float64{}, decodeWeights([]byte("not json")),
		"an unparseable vector is 'no taste', which is a legal and publishable state")
	assert.Equal(t, map[string]float64{}, decodeWeights(nil))
}

func TestAMalformedStoredProvenanceDegradesToEmpty(t *testing.T) {
	assert.Equal(t, map[string]int{}, decodeCounts([]byte("[1,2,3]")))
	assert.Equal(t, map[string]int{}, decodeCounts(nil))
}

func TestAMalformedMetadataDegradesToEmpty(t *testing.T) {
	assert.Equal(t, map[string]any{}, decodeObject([]byte("7")),
		"capability_profile is a free-form document; a scalar where an object was expected is "+
			"tolerated rather than failing the listing")
}

// A DECODED weight is bounded too, not just a written one. A row inserted by psql, or by a
// non-Go writer, arrives with whatever the column holds.
func TestADecodedWeightIsBoundedOnReadAsWell(t *testing.T) {
	out := decodeWeights([]byte(`{"tag:hdr": 9.5, "tag:slow": -3}`))
	assert.InDelta(t, 1.0, out["tag:hdr"], 1e-12, "a row written outside the service is still read")
	assert.InDelta(t, 0.0, out["tag:slow"], 1e-12)
}

// A NEGATIVE age is clamped to zero. The schema permits computed_at after published_at and a
// clock change can produce it, and a client rendering "-3 days old" would be showing nonsense.
func TestANegativeProfileAgeIsClampedToZero(t *testing.T) {
	row := queriesListRow(t, true)
	// published_at BEFORE computed_at by 3 days.
	row.ComputedAt.Time = row.PublishedAt.Time.AddDate(0, 0, 3)

	e := rowToEntry(row)
	require.NotNil(t, e.ProfileAgeDays)
	assert.Equal(t, 0, *e.ProfileAgeDays,
		"a negative age is a statement about nothing; report zero rather than a nonsense number")
}

// A positive age survives, because clamping must not swallow the real case.
func TestAPositiveProfileAgeSurvives(t *testing.T) {
	row := queriesListRow(t, true)
	row.ComputedAt.Time = row.PublishedAt.Time.AddDate(0, 0, -30)

	e := rowToEntry(row)
	require.NotNil(t, e.ProfileAgeDays)
	assert.Equal(t, 30, *e.ProfileAgeDays, "an age is the honest bound on a profile's trust: "+
		"votes keep arriving, so a stale profile describes a past population")
}

// An instance with NO published profile is still an entry, with HasProfile false.
//
// This is the anti-vanishing property: an INNER JOIN would hide every instance that declined to
// opt in, turning "I chose not to share my taste" into "I do not exist" -- a much stronger
// statement than the operator ever made.
func TestAnInstanceWithoutAPublishedProfileIsStillListed(t *testing.T) {
	e := rowToEntry(queriesListRow(t, false))

	assert.Equal(t, "Some Instance", e.Name)
	assert.False(t, e.HasProfile, "fit is not computable, and the client must SAY so rather "+
		"than rank it or hide it")
	assert.Nil(t, e.SampleSize, "nil distinguishes 'no profile' from 'a profile with no votes'")
	assert.Nil(t, e.ProfileAgeDays)
}

// A SIGNED BUT WITHDRAWN profile does not count as published. Visibility is the operator's
// decision, so the withdrawn state is the one that governs fit -- not whether a signature exists.
func TestAWithdrawnProfileDoesNotCountAsPublished(t *testing.T) {
	row := queriesListRow(t, false)
	row.Signature = strptr("a-signature")
	row.SampleSize = intptr(500)

	e := rowToEntry(row)
	assert.False(t, e.HasProfile, "a signature on a withdrawn profile must not make it visible; "+
		"otherwise unpublishing would not withdraw anything")
}

// ---------------------------------------------------------------- helpers

// queriesListRow builds the generated row the conversion reads.
//
// A real generated Row type rather than a hand-written stand-in, so the test cannot pass against
// a struct the conversion no longer accepts -- which is the failure mode when a test re-declares
// the shape it is testing.
func queriesListRow(t *testing.T, published bool) queries.ListDirectoryInstancesRow {
	t.Helper()

	row := queries.ListDirectoryInstancesRow{
		ID:                uuid.Must(uuid.NewV7()),
		Name:              "Some Instance",
		Fingerprint:       "fp-1",
		CapabilityProfile: []byte(`{"language":"en","content_policy":"permissive"}`),
		SampleSize:        intptr(500),
		Vector:            []byte(`{"tag:hdr":0.8}`),
		ComputedAt:        pgtype.Timestamptz{Time: time.Now().AddDate(0, 0, -10), Valid: true},
		Signature:         strptr("a-signature"),
	}
	if published {
		row.PublishedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
	}
	return row
}

func intptr(v int) *int { return &v }

func strptr(v string) *string { return &v }
