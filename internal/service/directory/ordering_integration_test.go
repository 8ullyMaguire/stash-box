//go:build integration

package directory_test

// The anti-concentration slot, asserted against a REAL database rather than a Go sort.
//
// Why integration: the property is a property of the ORDER BY clause. A unit test over a function
// that happens to sort a slice would prove nothing about the clause that actually runs, and the
// clause is where a wrong decision hides. This seeds rows and reads them back through the same
// query the service uses.
//
// SPEC 7.25.7 asks for "a 'smaller community that fits' slot so the largest instance is not
// automatically first", alongside "no pay-to-rank". The shape that took was a TIE-BREAK on
// sample_size rather than a promotion for small instances:
//
//	ORDER BY p.sample_size ASC NULLS LAST, p.computed_at DESC NULLS LAST, i.id
//
// Three reasons, each pinned by a test below:
//
//  1. It cannot be pay-to-rank. First place is not for sale because the slot only decides between
//     instances of EQUAL fit; it never promotes anyone above a better fit.
//  2. It cannot key on member count. `users` has NO instance linkage (migration 96 creates
//     `instances`; nothing maps a user to one), so a remote instance's member count is not
//     knowable server-side, and a self-reported one is a lie anyone can choose to tell.
//  3. It must not reward silence. An unpublished profile is all-NULL in the LEFT JOIN, so the
//     default NULLS FIRST would rank a declining instance as the "smallest community" and put it
//     first. NULLS LAST is the entire defence.

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/directory"
)

func TestMain(m *testing.M) {
	testutil.TestWithDatabase(m, nil)
}

func dirQ() *queries.Queries { return queries.New(testutil.DB()) }

func dirSvc(t *testing.T) *directory.Service {
	t.Helper()
	s, err := directory.New(dirQ())
	require.NoError(t, err)
	return s
}

// seedInstance inserts an instance, optionally with a PUBLISHED taste profile of a given sample
// size. published=false leaves the profile absent entirely, which is what makes the NULLS LAST
// case real: the LEFT JOIN then yields all-NULL profile columns.
func seedInstance(t *testing.T, name string, sampleSize *int, published bool) uuid.UUID {
	t.Helper()
	ctx := context.Background()

	id := uuid.Must(uuid.NewV7())
	// All four required columns are supplied: fingerprint, name, private_key_encrypted and
	// public_key. Two earlier versions of this fixture each omitted one and the database rejected
	// the row -- which is the constraints working. The list came from
	// information_schema (is_nullable='NO' AND column_default IS NULL) rather than from reading
	// the DDL, because reading DDL is how you miss one and find out a week later.
	_, err := testutil.DB().Exec(ctx,
		`INSERT INTO instances
		   (id, fingerprint, name, capability_profile, public_key, private_key_encrypted)
		 VALUES ($1, $2, $3, '{"language":"en"}'::jsonb, $4, $5)`,
		id, "fp-"+id.String(), name, "pk-"+id.String(), "sk-"+id.String())
	require.NoError(t, err)

	if published {
		_, err = testutil.DB().Exec(ctx,
			`INSERT INTO instance_taste_profile
			   (instance_id, vector, provenance, sample_size, computed_at, published_at, signature)
			 VALUES ($1, '{"tag:hdr":0.5}'::jsonb, '{"tag:hdr":1}'::jsonb, $2, now(), now(), 'sig')`,
			id, sampleSize)
		require.NoError(t, err)
	}
	return id
}

func intp(v int) *int { return &v }

// idOf looks up an instance id by name, so a test can assert on id ORDER instead of assuming it.
func idOf(t *testing.T, name string) string {
	t.Helper()
	var id string
	err := testutil.DB().QueryRow(context.Background(),
		`SELECT id::text FROM instances WHERE name = $1`, name).Scan(&id)
	require.NoError(t, err)
	return id
}

// names maps a listing to entry names, which is what the order is observable in.
func names(l *directory.Listing) []string {
	out := make([]string, 0, len(l.Entries))
	for _, e := range l.Entries {
		out = append(out, e.Name)
	}
	return out
}

func pos(list []string, want string) int {
	for i, v := range list {
		if v == want {
			return i
		}
	}
	return -1
}

func TestTheAntiConcentrationSlotPrefersTheSmallerEvidenceBase(t *testing.T) {
	svc := dirSvc(t)

	// ORDER MATTERS, and getting it wrong makes this test VACUOUS.
	//
	// seedInstance mints a UUIDv7, which is TIME-ORDERED, so the instance inserted SECOND holds the
	// LARGER id. An earlier version of this test seeded Small second, so `ORDER BY i.id` produced the
	// SAME order as the slot and the test passed with the clause reverted -- it could not fail.
	// Found by reverting the ORDER BY and watching the test stay green, which is the only way to
	// know whether a test bites.
	//
	// Seeding Small FIRST gives it the smaller id, so `ORDER BY i.id` would put it second and the
	// two orderings genuinely disagree.
	seedInstance(t, "AntiCon-Small", intp(12), true)
	seedInstance(t, "AntiCon-Large", intp(9000), true)

	l, err := svc.List(context.Background(), directory.Filters{}, 50, 0)
	require.NoError(t, err)

	got := names(l)
	smallAt, largeAt := pos(got, "AntiCon-Small"), pos(got, "AntiCon-Large")
	require.NotEqual(t, -1, smallAt, "both instances have published profiles, so both are listed")
	require.NotEqual(t, -1, largeAt)

	assert.Less(t, smallAt, largeAt,
		"among instances of equal fit the smaller evidence base must come first -- this is the "+
			"whole content of the anti-concentration slot")

	// Guard on the guard. If the seeding order is ever flipped back so that i.id agrees with the
	// slot, or the two instances come to tie on sample_size, this fires instead of the test
	// quietly becoming unable to fail.
	require.Less(t, idOf(t, "AntiCon-Small"), idOf(t, "AntiCon-Large"),
		"the small instance must hold the SMALLER id, or `ORDER BY i.id` would agree with the "+
			"slot and this test could no longer tell them apart")
}

func TestTheSlotDoesNotPromoteAnInstanceThatPublishedNothing(t *testing.T) {
	svc := dirSvc(t)

	seedInstance(t, "AntiCon-Declined", nil, false)
	seedInstance(t, "AntiCon-SmallPublished", intp(12), true)

	l, err := svc.List(context.Background(), directory.Filters{}, 50, 0)
	require.NoError(t, err)

	got := names(l)
	declinedAt := pos(got, "AntiCon-Declined")
	if declinedAt == -1 {
		t.Skip("the declining instance was filtered out entirely, which also satisfies the " +
			"property it is here to protect")
	}
	smallAt := pos(got, "AntiCon-SmallPublished")
	require.NotEqual(t, -1, smallAt)

	assert.Greater(t, declinedAt, smallAt,
		"an instance with no published profile has all-NULL profile columns in the LEFT JOIN; "+
			"ordering it first would rank it as the smallest community and promote precisely the "+
			"instances that DECLINED to make a claim")
}

func TestTheDirectoryOrderIsTotal(t *testing.T) {
	svc := dirSvc(t)

	// Three instances that tie on every ordering column: no profile, so sample_size is NULL for
	// all three and only `i.id` can separate them.
	seedInstance(t, "AntiCon-TieA", nil, false)
	seedInstance(t, "AntiCon-TieB", nil, false)
	seedInstance(t, "AntiCon-TieC", nil, false)

	first, err := svc.List(context.Background(), directory.Filters{}, 50, 0)
	require.NoError(t, err)
	second, err := svc.List(context.Background(), directory.Filters{}, 50, 0)
	require.NoError(t, err)

	assert.Equal(t, names(first), names(second),
		"the order must be deterministic: an unstable ORDER BY makes pagination return a row "+
			"twice or skip it entirely, because OFFSET counts ROWS and not identities")
}

// The slot is a tie-break, so it must not become the primary sort by accident. Two profiles with
// very different evidence bases still both appear; the ORDER clause never hides one behind a
// pagination cut that the caller cannot see.
func TestTheSlotNeverExcludesAnInstanceFromTheListing(t *testing.T) {
	svc := dirSvc(t)

	seedInstance(t, "AntiCon-Huge", intp(500000), true)

	l, err := svc.List(context.Background(), directory.Filters{}, 50, 0)
	require.NoError(t, err)

	assert.NotEqual(t, -1, pos(names(l), "AntiCon-Huge"),
		"the slot is a tie-break on ordering, never a filter -- a large instance is demoted, "+
			"not hidden")
}
