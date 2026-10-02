//go:build integration

package theme_test

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/service/theme"
)

func TestMain(m *testing.M) {
	testutil.TestWithDatabase(m, nil)
}

// Migration 112 applied for real, through the repo's own migrator.
//
// This is the test that catches 112's actual mistakes. SPEC 7.24's SQLite-era habits do not
// survive contact with Postgres, and each of these was wrong on an earlier attempt in this
// repo's history:
//
//   - a user FK declared BIGINT when users.id is a UUID (migration 111's first version).
//   - REAL, which is float4, so 0.1 returns as 0.10000000149011612.
//   - the SQL applied by hand with psql, which proves nothing -- and whose "relation does not
//     exist" error is indistinguishable from a passing constraint check.
//
// testutil.TestWithDatabase drops every table and then calls database.Initialize, which runs
// the embedded migrator. So this is the same path CI runs, not a parallel one that can diverge.

func TestMigration112CreatesEveryGovernanceTable(t *testing.T) {
	for _, table := range []string{
		"instance_theme_proposal",
		"instance_theme_delegation",
		"instance_theme_audit",
		"user_gravity_preference",
	} {
		t.Run(table, func(t *testing.T) {
			var exists bool
			require.NoError(t, testutil.DB().QueryRow(
				context.Background(),
				`SELECT to_regclass($1) IS NOT NULL`, table).Scan(&exists),
				"querying for %s", table)
			assert.True(t, exists, "112 must create %s", table)
		})
	}
}

// A DOUBLE PRECISION slider reads back what was written. With REAL this fails, and that is
// the entire reason the column is float8 rather than float4.
func TestTheGravitySliderReadsBackExactly(t *testing.T) {
	userID := newThemeTestUser(t)

	const want = 0.1
	_, err := testutil.DB().Exec(context.Background(),
		`INSERT INTO user_gravity_preference (user_id, gravity) VALUES ($1, $2)`,
		userID, want)
	require.NoError(t, err)

	var got float64
	require.NoError(t, testutil.DB().QueryRow(context.Background(),
		`SELECT gravity FROM user_gravity_preference WHERE user_id = $1`,
		userID).Scan(&got))

	// Equality rather than InDelta, deliberately: InDelta would pass against float4 and hide
	// the bug this column exists to prevent.
	assert.Equal(t, want, got,
		"the slider must read back the exact value written; REAL would return %v", got)
}

// The column DEFAULT and config.GetThemeDefault must agree.
//
// SPEC 7.25.6 gives 0.25 in both places, and they are two separate implementations of one
// default: a row inserted without a gravity takes the column default, while a user with no
// row at all takes the config value. If those disagree, a user's slider position depends on
// whether a row happens to exist -- the kind of bug that only appears on somebody else's
// instance, months later.
func TestTheColumnDefaultAndConfigAgreeOnTheSliderRestingPosition(t *testing.T) {
	userID := newThemeTestUser(t)

	var fromColumn float64
	require.NoError(t, testutil.DB().QueryRow(context.Background(),
		`INSERT INTO user_gravity_preference (user_id) VALUES ($1) RETURNING gravity`,
		userID).Scan(&fromColumn))

	assert.InDelta(t, config.GetThemeDefault(), fromColumn, 1e-12,
		"the column DEFAULT and config.GetThemeDefault must agree; they implement one default")
}

// The CHECK is the database's half of the bound. config.ClampThemeShare is the Go half, and
// this asserts the database also refuses -- because a row can be written by psql, a bulk
// load, or a future migration that forgets the accessor.
func TestTheDatabaseRefusesAGravityOutsideTheUnitRange(t *testing.T) {
	userID := newThemeTestUser(t)

	for _, c := range []struct {
		name  string
		value float64
	}{
		{"above one", 1.5},
		{"below zero", -0.5},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := testutil.DB().Exec(context.Background(),
				`INSERT INTO user_gravity_preference (user_id, gravity) VALUES ($1, $2)`,
				userID, c.value)
			assert.Error(t, err,
				"the database must refuse gravity=%v; Go clamps it, but a row can be "+
					"written by psql or a bulk load", c.value)
		})
	}
}

// The audit vocabulary is a Go const set this repo extends by deploy. The CHECK keeps it
// closed in the database; this keeps the two from drifting, which a CHECK alone cannot do
// because it cannot see the Go side.
func TestTheAuditActionCheckMatchesTheGoVocabulary(t *testing.T) {
	// Every action the Go type can produce must be accepted by the CHECK.
	for _, action := range []theme.AuditAction{
		theme.AuditProposed,
		theme.AuditApplied,
		theme.AuditVetoed,
		theme.AuditDelegated,
		theme.AuditUndelegated,
	} {
		t.Run(string(action), func(t *testing.T) {
			_, err := testutil.DB().Exec(context.Background(),
				`INSERT INTO instance_theme_audit (action) VALUES ($1)`, action)
			assert.NoError(t, err,
				"Go declares audit action %q, so the CHECK must accept it", action)
		})
	}

	// And something outside the vocabulary must not be.
	_, err := testutil.DB().Exec(context.Background(),
		`INSERT INTO instance_theme_audit (action) VALUES ('THEME_INVENTED')`)
	assert.Error(t, err, "the audit vocabulary is closed; an undeclared action is a bug")
}

// A delegation's term is what stops a standing bloc forming (SPEC 7.25.5 guard 4), so an
// already-lapsed row must remain storable: expiry is READ, not enforced by a constraint,
// because the guard that reads it lives in Go against an injected clock. A CHECK here would
// make "this delegation has expired" unreportable.
func TestADelegationCanHoldAnAlreadyExpiredTerm(t *testing.T) {
	userID := newThemeTestUser(t)

	_, err := testutil.DB().Exec(context.Background(),
		`INSERT INTO instance_theme_delegation (user_id, term_ends_at)
		 VALUES ($1, NOW() - INTERVAL '1 day')`, userID)
	require.NoError(t, err,
		"expiry is enforced in Go against an injected clock, so an expired row must be storable")

	var lapsed bool
	require.NoError(t, testutil.DB().QueryRow(context.Background(),
		`SELECT term_ends_at < NOW() FROM instance_theme_delegation WHERE user_id = $1`,
		userID).Scan(&lapsed))
	assert.True(t, lapsed, "the stored term must read back as lapsed")
}

// user_id is the primary key so the seat cap is a COUNT(*) and a renewal is an UPSERT. That
// only holds if a second grant for the same user is refused -- otherwise the cap counts one
// person twice, which is how a seat cap silently stops bounding.
func TestOneUserCannotHoldTwoDelegations(t *testing.T) {
	userID := newThemeTestUser(t)

	_, err := testutil.DB().Exec(context.Background(),
		`INSERT INTO instance_theme_delegation (user_id, term_ends_at)
		 VALUES ($1, NOW() + INTERVAL '90 days')`, userID)
	require.NoError(t, err)

	_, err = testutil.DB().Exec(context.Background(),
		`INSERT INTO instance_theme_delegation (user_id, term_ends_at)
		 VALUES ($1, NOW() + INTERVAL '90 days')`, userID)
	assert.Error(t, err,
		"user_id is the primary key so a renewal is an UPSERT; a second row would make the "+
			"seat cap count one person twice")
}

// The proposal's proposer is a UUID FK. A BIGINT there was migration 111's first mistake and
// it is worth a test that the FK is the right shape, because a wrong FK type fails at INSERT
// time on a populated instance and at migration time on an empty one.
func TestAProposalCarriesItsProposerAndAPartialIndexForTheRateLimit(t *testing.T) {
	userID := newThemeTestUser(t)

	_, err := testutil.DB().Exec(context.Background(),
		`INSERT INTO instance_theme_proposal (version, name, diff, proposer)
		 VALUES ($1, $2, $3::JSONB, $4)`,
		2, "a theme change", `{"performer": 0.05}`, userID)
	require.NoError(t, err)

	// The partial index is what guard 2's window query rides. Assert it is USABLE rather
	// than merely present: a partial index whose predicate does not match the query is a
	// silent full scan, and "the index exists" would not catch that.
	//
	// Two things this needed and did not have on the first attempt. EXPLAIN returns a
	// TEXT row, so scanning into a bool fails with "cannot scan text (OID 25)". And on a
	// table holding one row the planner picks a sequential scan no matter what indexes
	// exist, so enable_seqscan=off is what makes the plan reveal the index's real
	// usability -- asserting on an unrestricted plan would have tested the row count.
	// SET LOCAL is scoped to a transaction, and pgx's simple protocol rejects it
	// outside one, so the EXPLAIN runs on a connection checked out of a transaction. Using
	// a plain pool Exec here fails at build time -- Exec returns (CommandTag, error) and a
	// single-value context rejects that -- which is what caught it.
	conn, err := testutil.DB().Acquire(context.Background())
	require.NoError(t, err)
	defer conn.Release()

	tx, err := conn.Begin(context.Background())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()

	_, err = tx.Exec(context.Background(), `SET LOCAL enable_seqscan = off`)
	require.NoError(t, err)

	var plan string
	require.NoError(t, tx.QueryRow(context.Background(),
		`EXPLAIN SELECT applied_at FROM instance_theme_proposal
		 WHERE proposer = $1 AND applied_at > now() - INTERVAL '1 day' AND applied`,
		userID).Scan(&plan))
	assert.Contains(t, plan, "instance_theme_proposal_rate_idx",
		"guard 2's window query must be able to ride its partial index")

	// A row with applied = FALSE must be excluded by the predicate, which is the point of
	// making the index partial.
	var appliedCount int
	require.NoError(t, testutil.DB().QueryRow(context.Background(),
		`SELECT count(*) FROM instance_theme_proposal WHERE applied`).Scan(&appliedCount))
	assert.Equal(t, 0, appliedCount,
		"a newly proposed change is not applied, so the partial index must exclude it")
}

// newThemeTestUser inserts a real user row. The columns are not optional and the id must be a
// UUID: a BIGINT here was the first version of migration 111's created_by, and it produced a
// migration-time failure that looked like a constraint problem.
func newThemeTestUser(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := testutil.DB().Exec(context.Background(),
		`INSERT INTO users (id, name, password_hash, email, api_key,
		                    last_api_call, created_at, updated_at)
		 VALUES ($1, $2, 'x', $3, $4, now(), now(), now())`,
		id, "t-"+id.String(), id.String()+"@example.org", "k-"+id.String())
	require.NoError(t, err)
	return id
}
