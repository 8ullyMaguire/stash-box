//go:build integration

package instance_test

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	dbtest "github.com/stashapp/stash-box/internal/database/testutil"
)

// Phase 4 Step 1: instance identity and federation keys (SPEC §7.2, §7.17.1).
//
// This package asserts SCHEMA properties, so it goes to dbtest.DB() and writes
// SQL rather than calling a service: a service method can silently decline to
// ask the question, and "the service never asked" is indistinguishable from
// "the constraint rejected this" when you test through the service.
//
// Needs its own TestMain: dbtest.initPostgres drops every table before the tests
// run, so the database cannot be shared with another package in the same binary.

func TestMain(m *testing.M) {
	dbtest.TestWithDatabase(m, nil)
}

func insertInstance(t *testing.T, ctx context.Context, fingerprint string) uuid.UUID {
	t.Helper()
	db := dbtest.DB()
	require.NotNil(t, db, "dbtest.DB() is nil: TestMain did not run")
	_, err := db.Exec(ctx, `
		INSERT INTO instances (fingerprint, name, public_key, private_key_encrypted)
		VALUES ($1, $2, $3, $4)`,
		fingerprint, "instance-"+fingerprint, "pub-"+fingerprint, "enc-"+fingerprint)
	require.NoError(t, err, "an instance row must insert with the NOT NULL "+
		"defaults doing their job (capability_profile, trust_thresholds, "+
		"federation_keys, roles)")
	return instanceIDFor(t, ctx, fingerprint)
}

func instanceIDFor(t *testing.T, ctx context.Context, fingerprint string) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	err := dbtest.DB().QueryRow(ctx,
		`SELECT id FROM instances WHERE fingerprint = $1`, fingerprint).Scan(&id)
	require.NoError(t, err)
	return id
}

// The failure this exists to stop: cosine similarity between two taste vectors
// of different dimensionality does not raise, it returns a plausible number, and
// the peer selector ranks by it.
//
// The plan (docs/plans/feature-phase-4-federation-mesh.md, Step 1) states this
// "is not expressible as a CHECK because CHECK cannot call a jsonb function on
// a jsonb column safely across versions" and requires it be enforced in the
// service layer instead. THAT IS WRONG, and it was measured rather than assumed:
//
//	CREATE TABLE ck_probe (dims integer NOT NULL, vec jsonb NOT NULL);
//	ALTER TABLE ck_probe ADD CONSTRAINT ck_probe_dim
//	    CHECK (jsonb_array_length(vec) = dims);
//	INSERT INTO ck_probe VALUES (3, '[0.1,0.2,0.3]');  -- INSERT 0 1
//	INSERT INTO ck_probe VALUES (7, '[0.1,0.2,0.3]');  -- ERROR: new row for
//	    relation "ck_probe" violates check constraint "ck_probe_dim"
//
// jsonb_array_length is IMMUTABLE (provolatile = 'i'), so it is a legal CHECK
// expression and the constraint refuses the mismatch at the database. Enforcing
// it in Go alone would leave every non-Go writer -- a migration, a psql session,
// a service in another language -- free to write a wrong-dimension vector. The
// constraint is in the schema for that reason, and this test pins it.
func TestAnInstanceCannotPublishATasteVectorOfTheWrongDimension(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	require.NotNil(t, db)
	id := insertInstance(t, ctx, "aabbccdd0011")

	vector, err := json.Marshal([]float64{0.1, 0.2, 0.3})
	require.NoError(t, err)

	// The MATCHING pair stores. Without this the refusal below would be
	// vacuous: a constraint that refuses everything also "refuses" a mismatch.
	_, err = db.Exec(ctx, `
		INSERT INTO instance_taste_vectors (instance_id, dimensions, vector)
		VALUES ($1, $2, $3)`, id, 3, vector)
	require.NoError(t, err,
		"a taste vector whose length equals its declared dimension must store")

	// The MISMATCHED pair, on a different instance so a refusal cannot be
	// confused with a duplicate-key rejection.
	_, err = db.Exec(ctx, `
		INSERT INTO instance_taste_vectors (instance_id, dimensions, vector)
		VALUES ($1, $2, $3)`, insertInstance(t, ctx, "aabbccdd0022"), 7, vector)
	require.Error(t, err,
		"a taste vector whose declared dimension differs from its length must be "+
			"refused by the schema: cosine similarity across dimensions is "+
			"undefined and returns a plausible number rather than an error")

	// Pin the reason, not merely that an error happened. A NOT NULL or FK
	// violation would satisfy require.Error identically, and the SQLSTATE plus
	// the constraint NAME are what tell them apart.
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr, "the refusal must be the CHECK, not another constraint")
	require.Equal(t, "23514", pgErr.SQLState(),
		"23514 is check_violation; any other SQLSTATE means a different "+
			"constraint rejected this and the dimension check is not proven")
	require.Equal(t, "instance_taste_vectors_length_matches_dimensions", pgErr.ConstraintName,
		"a wrong-dimension vector must be refused by the LENGTH check "+
			"specifically: the positivity check and this one can both reject, "+
			"and the name is the only thing that says which")
}

// dimensions is the field a caller can get wrong by accident (a division, a
// missing column, a vector that failed to build), so zero and negative are
// refused by the positivity check.
//
// The FIXTURE IS THE POINT and it is counter-intuitive. Testing dims=0 with a
// two-element vector proves nothing about positivity: the LENGTH check rejects
// it first (2 <> 0) and the positivity check is never evaluated. That is
// precisely how the first version of this test passed with the positivity check
// deleted -- mutation M2 SURVIVED. The only values that reach positivity while
// the length check is satisfied are an EMPTY vector at dims=0 (0 = 0) and any
// negative dims (a length can never be negative). Without this observation a
// mutation of one constraint is covered by the other's test.
func TestTasteVectorDimensionsMustBePositive(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	require.NotNil(t, db)

	cases := []struct {
		name string
		dims int
		vec  string
	}{
		{"zero with an empty vector, which satisfies the length check", 0, `[]`},
		{"negative, which no array length can match", -1, `[1]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.Exec(ctx, `
				INSERT INTO instance_taste_vectors (instance_id, dimensions, vector)
				VALUES ($1, $2, $3)`,
				insertInstance(t, ctx, "pos-"+strconv.Itoa(tc.dims)), tc.dims, tc.vec)
			require.Error(t, err,
				"dimensions=%d is not a vector length and similarity over it is "+
					"meaningless", tc.dims)

			var pgErr *pgconn.PgError
			require.ErrorAs(t, err, &pgErr)
			require.Equal(t, "instance_taste_vectors_dimensions_positive", pgErr.ConstraintName,
				"this fixture must reach the POSITIVITY check, not be refused by "+
					"the length check first; if it is, the fixture is masking the "+
					"constraint it is meant to prove")
		})
	}
}

// The array must hold NUMBERS. A vector of strings or objects is not a taste
// vector, and nothing downstream would say so: cosine similarity over a
// non-numeric JSONB silently yields 0 rather than an error.
//
// This row did not exist until mutation M5 (removing the numeric-element CHECK)
// SURVIVED -- the constraint was in the schema with no test reaching it.
func TestTasteVectorElementsMustBeNumbers(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	require.NotNil(t, db)

	cases := []struct {
		name string
		dims int
		vec  string
	}{
		{"strings of the right length", 2, `["a","b"]`},
		{"an object", 1, `[{"x":1}]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.Exec(ctx, `
				INSERT INTO instance_taste_vectors (instance_id, dimensions, vector)
				VALUES ($1, $2, $3)`,
				insertInstance(t, ctx, "elem-"+tc.vec), tc.dims, tc.vec)
			require.Error(t, err,
				"a vector of non-numbers is not a taste vector; similarity over "+
					"it returns 0 instead of failing")

			var pgErr *pgconn.PgError
			require.ErrorAs(t, err, &pgErr)
			require.Equal(t, "instance_taste_vector_elements_are_numbers", pgErr.ConstraintName,
				"the length check must not be what rejects this: the length is "+
					"correct by construction, so only the element-type check can")
		})
	}

	// The valid case, so the two refusals above are not vacuous -- a constraint
	// that refuses everything also "refuses" a bad vector.
	_, err := db.Exec(ctx, `
		INSERT INTO instance_taste_vectors (instance_id, dimensions, vector)
		VALUES ($1, $2, $3)`,
		insertInstance(t, ctx, "elem-good"), 2, `[0.5,0.5]`)
	require.NoError(t, err, "a vector of numbers of the right length must store")
}

// A taste vector for an instance that does not exist must not store: the FK is
// what keeps a vector from outliving the instance it describes, and a vector
// with no owner is the shape a stale export takes.
func TestTasteVectorRequiresAnExistingInstance(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	require.NotNil(t, db)

	vector, err := json.Marshal([]float64{1, 2})
	require.NoError(t, err)
	_, err = db.Exec(ctx, `
		INSERT INTO instance_taste_vectors (instance_id, dimensions, vector)
		VALUES ($1, $2, $3)`, uuid.Must(uuid.NewV7()), 2, vector)
	require.Error(t, err, "a taste vector must not orphan: the FK is the guarantee")
}

// The instance fingerprint is the mesh's stable identity (SPEC §7.2), so two
// rows claiming one fingerprint is exactly the double-count the UNIQUE exists to
// stop -- the same reason federation_peers.instance_id is unique in migration 89.
func TestInstanceFingerprintIsUnique(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	require.NotNil(t, db)

	insertInstance(t, ctx, "dupfingerprint")
	_, err := db.Exec(ctx, `
		INSERT INTO instances (fingerprint, name, public_key, private_key_encrypted)
		VALUES ($1, $2, $3, $4)`,
		"dupfingerprint", "second", "pub2", "enc2")
	require.Error(t, err,
		"the same instance entered twice would be asked twice and counted twice")
}
