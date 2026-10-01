//go:build integration

package completion_test

// Gate 4 of docs/plan/phase-3a-curation-completeness.md, and the only gate in the
// first block whose subject is the SCHEMA rather than a service.
//
// Plan gate 4: "An unsourced expected total is rejected at the schema. Attempt the insert
// without source_id; expect a constraint violation, not a service error."
//
// The distinction in that sentence is the whole test. A service-layer check produces an
// error string; a schema check produces a constraint violation. They are not the same
// guarantee, because a service check can be bypassed by any other writer — an import, a
// maintenance script, a future code path — while a NOT NULL cannot. SPEC §7.24.2 says an
// unsourced total is "a rumour that silently deflates every completion score on the
// instance", and the only defence that survives a new writer is the one the database
// enforces.
//
// So every test here writes through `testutil.DB().Exec` and never calls a service. A
// test that went through a service would pass against an implementation whose Go guard
// did the refusing and whose column was nullable — which is the exact shape this gate
// exists to rule out.

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
)

// constraintName pulls the CONSTRAINT out of a Postgres error.
//
// SQLSTATE alone is not the discriminator: every CHECK returns 23514, so asserting on the
// state proves only that SOME constraint fired. The name says which one, which is the
// difference between "the schema refuses this" and "the schema refuses something".
func constraintName(t *testing.T, err error) string {
	t.Helper()
	require.Error(t, err, "expected a constraint violation")
	return err.Error()
}

// TestAnUnsourcedExpectedTotalIsRefusedByTheSchema is Gate 4.
//
// The refusal is asserted on the COLUMN, because the column is the claim. An expected
// total is a statement about the world — "this studio's site lists 412 scenes" — and a
// statement with no source is a rumour. Every completion score on the instance divides by
// this number, so one unsourced total does not make one entity wrong, it makes every
// entity of that type wrong in a direction nobody can see.
func TestAnUnsourcedExpectedTotalIsRefusedByTheSchema(t *testing.T) {
	db := testutil.DB()
	ctx := context.Background()

	_, err := db.Exec(ctx, `
		INSERT INTO expected_totals (id, entity_type, entity_id, total, asserted_by)
		VALUES ($1, 'studio', $2, 412, $3)`,
		uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()))
	require.Error(t, err, "an expected total with no source_id must be refused")

	msg := constraintName(t, err)
	assert.Contains(t, msg, "source_id",
		"the refusal must NAME source_id, so the writer knows which claim was unsourced")
	assert.Contains(t, msg, "not-null",
		"and it must be a NOT NULL violation, not a service-level string")
}

// TestASourcedExpectedTotalIsAccepted is the control, and without it the gate above is
// satisfiable by a column that refuses everything.
//
// Measured before it existed: the same row with a source_id inserted, and the migration's
// other two constraints fired for real — `expected_totals_total_positive` on total = 0,
// `index_expected_totals_entity` on a second total for one entity. So the table is not
// simply closed.
func TestASourcedExpectedTotalIsAccepted(t *testing.T) {
	db := testutil.DB()
	ctx := context.Background()

	_, err := db.Exec(ctx, `
		INSERT INTO expected_totals (id, entity_type, entity_id, total, source_id, asserted_by)
		VALUES ($1, 'studio', $2, 412, $3, $4)`,
		uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()),
		uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()))
	require.NoError(t, err, "a SOURCED total is the legitimate case and must be accepted")
}

// TestATotalOfZeroIsRefused covers the boundary the CHECK exists for.
//
// Zero is not a claim about the world, it is the absence of a claim wearing a number.
// "This studio has no scenes" is expressed by DELETING the row, which returns the score
// to its denominator-free state; a row pinned at 0 would instead say "complete, zero
// items", which is a different and wrong statement.
func TestATotalOfZeroIsRefused(t *testing.T) {
	db := testutil.DB()
	ctx := context.Background()

	_, err := db.Exec(ctx, `
		INSERT INTO expected_totals (id, entity_type, entity_id, total, source_id, asserted_by)
		VALUES ($1, 'studio', $2, 0, $3, $4)`,
		uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()),
		uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()))
	require.Error(t, err, "total = 0 is the absence of a claim, not a claim")
	assert.Contains(t, constraintName(t, err), "expected_totals_total_positive",
		"the refusal must name the constraint, so a later edit to the CHECK is visible")
}

// TestASecondTotalForOneEntityIsRefused pins the uniqueness, because a second total means
// the completion score divides by whichever row the query returns first — and which one
// that is depends on the query plan.
func TestASecondTotalForOneEntityIsRefused(t *testing.T) {
	db := testutil.DB()
	ctx := context.Background()

	studio := uuid.Must(uuid.NewV7())
	_, err := db.Exec(ctx, `
		INSERT INTO expected_totals (id, entity_type, entity_id, total, source_id, asserted_by)
		VALUES ($1, 'studio', $2, 400, $3, $4)`,
		uuid.Must(uuid.NewV7()), studio, uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()))
	require.NoError(t, err, "the first total is legitimate")

	_, err = db.Exec(ctx, `
		INSERT INTO expected_totals (id, entity_type, entity_id, total, source_id, asserted_by)
		VALUES ($1, 'studio', $2, 450, $3, $4)`,
		uuid.Must(uuid.NewV7()), studio, uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()))
	require.Error(t, err, "one entity, one live denominator")
	assert.Contains(t, constraintName(t, err), "index_expected_totals_entity")
}
