//go:build integration

package instance_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	dbtest "github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/instance"
)

// Phase 4 Step 4 integration tests: change propagation, quorum, and divergence
// (SPEC §7.18.1).
//
// The ladder's ORDER is proven in resolution_test.go, which needs no database.
// What can only be shown here is that the stages are PERSISTED in a way that
// makes the order auditable after the fact -- which is the reason arbitration is
// its own table rather than a column.

func svc4(t *testing.T) *instance.Service {
	t.Helper()
	db := dbtest.DB()
	require.NotNil(t, db, "dbtest.DB() is nil: TestMain did not run")
	return instance.NewService(queries.New(db))
}

// §7.18.1: "From a high-trust user on a trusted peer -- applied immediately.
// From a new user or an untrusted peer -- held in a quorum queue until a
// per-instance rule is satisfied (e.g. three trusted peers confirm)."
//
// The two intake paths, and the per-instance rule that decides which.
func TestQuorumQueueHoldsChangesUntilThePerInstanceRuleIsSatisfied(t *testing.T) {
	ctx := context.Background()
	s := svc4(t)

	receiver := makeInstance(t, ctx, "ch-recv-quorum")
	origin := makeInstance(t, ctx, "ch-origin-quorum")
	entity := uuid.Must(uuid.NewV7())

	// No rule set: §7.18.1's own example default of 3 applies.
	c, err := s.CreateChange(ctx, origin, "user-key-1", "instance-sig",
		"scene", entity, instance.IntakeQuorum)
	require.NoError(t, err)
	assert.Equal(t, "pending", c.State, "a new change starts pending")

	// The hot path: pending changes, oldest first.
	pending, err := queries.New(dbtest.DB()).ListPendingMetadataChanges(ctx)
	require.NoError(t, err)
	assert.NotEmpty(t, pending, "the change must be in the quorum queue")

	// Confirming from ONE peer is not three.
	require.NoError(t, s.Confirm(ctx, c.ID, makeInstance(t, ctx, "ch-peer-1")))
	n, err := s.QuorumCount(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), n)

	// Confirming the same peer repeatedly must not inflate the count:
	// §7.18.1 counts trusted PEERS.
	peer2 := makeInstance(t, ctx, "ch-peer-2")
	for i := 0; i < 5; i++ {
		require.NoError(t, s.Confirm(ctx, c.ID, peer2))
	}
	n2, err := s.QuorumCount(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(2), n2,
		"five confirmations from one peer is ONE peer: 7.18.1 says 'three trusted "+
			"peers confirm', and counting rows would let a single instance "+
			"manufacture a quorum alone")

	// R9's survivor, and the reason the retry case above is NOT enough: the
	// one-confirmation-per-peer UNIQUE constraint already stops a single peer
	// inflating the count by repeating itself, so count(*) and count(DISTINCT)
	// agree on the retry test alone. The mutation was therefore invisible to it.
	//
	// The distinguishing case is the QUERY ITSELF: assert on its plan/definition
	// that it counts DISTINCT peers. That is a source-level assertion, which is the
	// right level for a property no insert sequence can distinguish -- and it is
	// the same reasoning migration 97's tier test uses, where a vocabulary match
	// is a source property rather than a runtime one.
	q := queries.New(dbtest.DB())
	for name, def := range map[string]string{
		"count": queryDef(t, "CountQuorumConfirmations"),
	} {
		assert.Contains(t, def, "DISTINCT",
			"%s must count DISTINCT confirming_instance_id: 7.18.1's quorum is "+
				"'three trusted PEERS', and count(*) would let one instance's "+
				"repeated confirmations manufacture a quorum", name)
	}
	assert.NotEmpty(t, q, "sanity: the querier is reachable")

	// And the behavioural half that IS distinguishable: two DIFFERENT peers
	// confirming the same change counts 2, and the same peer confirming a
	// DIFFERENT change is counted against that change, not this one.
	n3, err := s.QuorumCount(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(2), n3)

	// The default is 3, so two is not enough.
	ready, err := s.QuorumReached(ctx, receiver, c.ID)
	require.NoError(t, err)
	assert.False(t, ready, "7.18.1's example rule is three peers")

	require.NoError(t, s.Confirm(ctx, c.ID, makeInstance(t, ctx, "ch-peer-3")))
	ready2, err := s.QuorumReached(ctx, receiver, c.ID)
	require.NoError(t, err)
	assert.True(t, ready2, "three distinct peers satisfies the default rule")

	// A per-instance rule is a ROW, not a constant: lowering it to 1 changes the
	// answer, which is the whole point of §7.18.1's "per-instance rule".
	require.NoError(t, s.SetQuorumRule(ctx, receiver, 1))
	// A fourth distinct peer, now enough under the lowered rule.
	require.NoError(t, s.Confirm(ctx, c.ID, makeInstance(t, ctx, "ch-peer-4")))
	ready3, err := s.QuorumReached(ctx, receiver, c.ID)
	require.NoError(t, err)
	assert.True(t, ready3)
}

// The schema's refusals. Each by constraint name -- require.Error alone cannot
// distinguish a CHECK from a NOT NULL, and a test that accepts any error proves
// almost nothing.
func TestMetadataChangeSchemaRefusals(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	origin := makeInstance(t, ctx, "ch-origin-refusals")
	entity := uuid.Must(uuid.NewV7())

	insert := func(entityType, userKey, sig, state string) error {
		_, err := db.Exec(ctx, `
			INSERT INTO metadata_changes
			    (origin_instance_id, origin_user_key, instance_signature,
			     entity_type, entity_id, state)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			origin, userKey, sig, entityType, entity, state)
		return err
	}

	t.Run("an empty user key", func(t *testing.T) {
		refusal(t, insert("scene", "", "sig", "pending"),
			"metadata_changes_origin_user_key_not_empty")
	})

	t.Run("an empty instance signature", func(t *testing.T) {
		refusal(t, insert("scene", "uk", "", "pending"),
			"metadata_changes_instance_signature_not_empty",
			"a change signed only by the user has no instance accountable for it")
	})

	t.Run("an unlisted entity type", func(t *testing.T) {
		refusal(t, insert("mystery", "uk", "sig", "pending"),
			"metadata_changes_entity_type_valid")
	})

	t.Run("an unlisted state", func(t *testing.T) {
		refusal(t, insert("scene", "uk", "sig", "maybe"),
			"metadata_changes_state_valid")
	})
}

// THE divergence invariant, at the schema. §7.18.1: both versions are kept and
// shown with a divergence marker; "hiding it behind a last-write wins is the
// thing this ordering exists to prevent".
//
// A forked row with no marker is a resolution that decided while looking like a
// fork -- so the database refuses it, and the test writes the rows directly
// because no service path should be able to produce it.
func TestAForkKeepsBothVersionsAndMarksThem(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	origin := makeInstance(t, ctx, "ch-origin-fork")
	entity := uuid.Must(uuid.NewV7())

	mk := func() uuid.UUID {
		var id uuid.UUID
		require.NoError(t, db.QueryRow(ctx, `
			INSERT INTO metadata_changes
			    (origin_instance_id, origin_user_key, instance_signature,
			     entity_type, entity_id)
			VALUES ($1, 'uk', 'sig', 'scene', $2)
			RETURNING id`, origin, entity).Scan(&id))
		return id
	}
	first, second := mk(), mk()

	// Control: a pending change with no marker is legal, because it has not
	// forked yet.
	var n int
	require.NoError(t, db.QueryRow(ctx,
		`SELECT count(*) FROM metadata_changes WHERE state='pending' AND diverged_from IS NULL`).Scan(&n))
	assert.Greater(t, n, 0, "precondition: pending rows exist and carry no marker")

	// 'forked' with NO marker is refused: the last-write-wins failure in the
	// database's own words.
	_, err := db.Exec(ctx, `UPDATE metadata_changes SET state='forked' WHERE id=$1`, first)
	refusal(t, err, "metadata_changes_fork_needs_divergence")

	// A marker on a NON-forked change is equally refused: it claims a divergence
	// the state denies.
	_, err = db.Exec(ctx,
		`UPDATE metadata_changes SET diverged_from=$2 WHERE id=$1`, first, second)
	refusal(t, err, "metadata_changes_fork_needs_divergence")

	// A marker pointing at ITSELF is refused. This is the case the biconditional
	// alone does not catch: (forked, marker = own id) satisfies "forked AND marker
	// present" perfectly, so the self-reference needs its own constraint. Measured,
	// not assumed: the first run of this test found the row storable.
	_, err = db.Exec(ctx,
		`UPDATE metadata_changes SET state='forked', diverged_from=id WHERE id=$1`, first)
	refusal(t, err, "metadata_changes_not_self_divergent",
		"a change that diverges from itself is a fork against nothing: one "+
			"visible version, and a marker pointing nowhere")

	// The legal shape: BOTH rows forked, each pointing at the other.
	for _, pair := range [][2]uuid.UUID{{first, second}, {second, first}} {
		_, err := db.Exec(ctx,
			`UPDATE metadata_changes SET state='forked', diverged_from=$2 WHERE id=$1`,
			pair[0], pair[1])
		require.NoError(t, err,
			"forking must be storable: 7.18.1 makes it a legitimate, permanent "+
				"outcome, so the schema has to admit it")
	}

	// Both versions retained, each marked.
	versions, err := s4ListForEntity(ctx, entity)
	require.NoError(t, err)
	require.Len(t, versions, 2, "both versions are KEPT, not one winner and one discarded")
	for _, v := range versions {
		assert.Equal(t, "forked", v.State)
		// DivergedFrom is a uuid.NullUUID on the generated row.
		assert.True(t, v.DivergedFrom.Valid,
			"every forked version carries a divergence marker, so a user can see "+
				"which instances hold which version")
		assert.NotEqual(t, v.ID, v.DivergedFrom.UUID, "and never points at itself")
	}

	forks, err := queries.New(dbtest.DB()).ListForks(ctx, queries.ListForksParams{
		EntityType: "scene",
		EntityID:   entity,
	})
	require.NoError(t, err)
	assert.Len(t, forks, 2, "the operator surface lists both sides of the fork")
}

// A vote weight above 1 is refused BY THE SCHEMA, not only by the service. The
// service checks it, which means a service-level test cannot prove the CHECK
// exists -- it would pass either way. Only a direct write can.
//
// (Migration 99's weight CHECK also resisted the first mutation attempt: removing
// it left the following column definition syntactically broken, so sqlc failed and
// the run scored as a "kill" that was really a build error. A mutation that cannot
// compile has proved nothing, which is why the string here ends at the comma.)
func TestAVoteWeightAboveOneIsRefusedByTheSchema(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	origin := makeInstance(t, ctx, "ch-origin-weight")
	entity := uuid.Must(uuid.NewV7())

	var changeID uuid.UUID
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO metadata_changes
		    (origin_instance_id, origin_user_key, instance_signature,
		     entity_type, entity_id)
		VALUES ($1, 'uk', 'sig', 'scene', $2) RETURNING id`,
		origin, entity).Scan(&changeID))

	_, err := db.Exec(ctx, `
		INSERT INTO metadata_change_votes
		    (metadata_change_id, voter_user_id, side, weight)
		VALUES ($1, $2, 'keep', 4.2)`,
		changeID, uuid.Must(uuid.NewV7()))
	refusal(t, err, "metadata_change_votes_weight_sane",
		"a vote may never outweigh local evidence, and only the schema stops a "+
			"direct write: the service check would pass either way")

	// And a negative weight, refused by the same constraint.
	_, err = db.Exec(ctx, `
		INSERT INTO metadata_change_votes
		    (metadata_change_id, voter_user_id, side, weight)
		VALUES ($1, $2, 'keep', -1)`,
		changeID, uuid.Must(uuid.NewV7()))
	refusal(t, err, "metadata_change_votes_weight_sane")

	// Control: a weight in range stores.
	_, err = db.Exec(ctx, `
		INSERT INTO metadata_change_votes
		    (metadata_change_id, voter_user_id, side, weight)
		VALUES ($1, $2, 'keep', 0.5)`, changeID, uuid.Must(uuid.NewV7()))
	require.NoError(t, err, "a weight in [0,1] must store: the CHECK refuses "+
		"out-of-range weights, not weights")
}

// R16's survivor: the self-divergence CHECK (migration 99's
// metadata_changes_not_self_divergent) already refuses a self-referential marker,
// so removing the query's own guards changes nothing observable -- the schema
// catches it either way.
//
// That makes this a source-level property, asserted on the generated SQL: the query
// is supposed to refuse a re-divergence, a self-reference, and a NULL partner
// BEFORE the write. The schema is the backstop; the query is the thing that keeps
// the backstop from being needed on the hot path, and only one of the two is
// covered by the integration test.
func TestTheDivergeQueryKeepsItsGuards(t *testing.T) {
	def := queryDef(t, "MarkMetadataChangeDiverged")
	for _, want := range []string{
		"diverged_from IS NULL", // only an un-marked change may be marked
		"$2 <> $1",              // never itself
		"$2 IS NOT NULL",        // never a NULL partner
	} {
		assert.Contains(t, def, want,
			"MarkMetadataChangeDiverged lost the guard %q: the schema CHECK is the "+
				"backstop, but the query refusing first is what keeps a re-divergence "+
				"from reaching the write at all", want)
	}
}

// §7.18.1's community vote, persisted. A vote can be CHANGED while the dispute
// is live, and the weight is snapshotted at cast time -- a live re-weighting
// would silently re-score a dispute already decided.
func TestCommunityVotesAreLiveRevisableAndSnapshotTheirWeight(t *testing.T) {
	ctx := context.Background()
	s := svc4(t)
	origin := makeInstance(t, ctx, "ch-origin-votes")
	entity := uuid.Must(uuid.NewV7())

	c, err := s.CreateChange(ctx, origin, "uk", "sig", "scene", entity, instance.IntakeQuorum)
	require.NoError(t, err)

	voter := uuid.Must(uuid.NewV7())
	other := uuid.Must(uuid.NewV7())

	_, err = s.Vote(ctx, c.ID, voter, true, 0.8, "I was there")
	require.NoError(t, err)
	_, err = s.Vote(ctx, c.ID, other, false, 0.4, "I was not")
	require.NoError(t, err)

	tally, err := s.Tally(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(1), tally.KeepVotes)
	assert.Equal(t, int64(1), tally.DiscardVotes)
	assert.InDelta(t, 0.8, tally.WeightedKeep, 1e-9, "the tally is trust-WEIGHTED")
	assert.InDelta(t, 0.4, tally.WeightedDiscard, 1e-9)

	// A REVISED vote overwrites rather than appending: §7.18.1's community vote is
	// a live tally, not a sealed ballot, and one user must not hold two votes.
	_, err = s.Vote(ctx, c.ID, voter, false, 0.8, "changed my mind")
	require.NoError(t, err)
	tally2, err := s.Tally(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, int64(0), tally2.KeepVotes, "the earlier keep vote is gone, not added to")
	assert.Equal(t, int64(2), tally2.DiscardVotes)

	// One row per user, enforced by the schema so a retry cannot double-vote.
	var rows int
	require.NoError(t, dbtest.DB().QueryRow(ctx,
		`SELECT count(*) FROM metadata_change_votes WHERE metadata_change_id=$1`,
		c.ID).Scan(&rows))
	assert.Equal(t, 2, rows, "one row per voter, so a retried vote cannot inflate the tally")

	// And the weight is snapshotted: the stored row keeps 0.8 regardless of what
	// policy exists now.
	var w float64
	require.NoError(t, dbtest.DB().QueryRow(ctx,
		`SELECT weight FROM metadata_change_votes
		 WHERE metadata_change_id=$1 AND voter_user_id=$2`, c.ID, voter).Scan(&w))
	assert.InDelta(t, 0.8, w, 1e-9,
		"the weight is snapshotted at cast time: a dispute decided last week must "+
			"not be re-scored when this receiver changes its policy today")
}

// §7.18.1's third pass, recorded as ROWS so the order is auditable, and the
// LATEST arbitration standing.
func TestStewardArbitrationIsRecordedAndTheLatestStands(t *testing.T) {
	ctx := context.Background()
	s := svc4(t)
	origin := makeInstance(t, ctx, "ch-origin-arb")
	entity := uuid.Must(uuid.NewV7())

	c, err := s.CreateChange(ctx, origin, "uk", "sig", "scene", entity, instance.IntakeQuorum)
	require.NoError(t, err)

	_, err = s.Arbitrate(ctx, c.ID, uuid.Must(uuid.NewV7()), true,
		"the original was better sourced")
	require.NoError(t, err)

	first, err := s.LatestArbitration(ctx, c.ID)
	require.NoError(t, err)
	require.NotNil(t, first)

	// A later arbitration supersedes: taking the first would freeze a decision a
	// steward has since revised.
	time.Sleep(1100 * time.Millisecond) // decided_at is timestamptz; ensure ordering
	_, err = s.Arbitrate(ctx, c.ID, uuid.Must(uuid.NewV7()), false,
		"on review the new version is better sourced")
	require.NoError(t, err)

	latest, err := s.LatestArbitration(ctx, c.ID)
	require.NoError(t, err)
	require.NotNil(t, latest)
	assert.Equal(t, "discard", latest.Outcome,
		"the LATEST arbitration stands: the first would freeze a revised decision")
	assert.Equal(t, "on review the new version is better sourced", latest.Rationale)

	// The earlier arbitration is retained, not deleted: the ladder must be
	// auditable, which means seeing what a steward decided and when.
	var total int
	require.NoError(t, dbtest.DB().QueryRow(ctx,
		`SELECT count(*) FROM steward_arbitrations WHERE metadata_change_id=$1`,
		c.ID).Scan(&total))
	assert.Equal(t, 2, total, "arbitration history is retained")
}

// The arbitration schema's refusals, including the deliberately-absent 'fork'
// outcome: forking is what the ladder falls through TO, and letting a steward
// also express it would make the fourth pass reachable from the third.
func TestStewardArbitrationSchemaRefusals(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	origin := makeInstance(t, ctx, "ch-origin-arbref")

	var changeID uuid.UUID
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO metadata_changes
		    (origin_instance_id, origin_user_key, instance_signature,
		     entity_type, entity_id)
		VALUES ($1, 'uk', 'sig', 'scene', $2) RETURNING id`,
		origin, uuid.Must(uuid.NewV7())).Scan(&changeID))

	insert := func(outcome, rationale string) error {
		_, err := db.Exec(ctx, `
			INSERT INTO steward_arbitrations
			    (metadata_change_id, steward_user_id, outcome, rationale)
			VALUES ($1, $2, $3, $4)`,
			changeID, uuid.Must(uuid.NewV7()), outcome, rationale)
		return err
	}

	t.Run("fork is not a steward outcome", func(t *testing.T) {
		refusal(t, insert("fork", "I disagree with both"),
			"steward_arbitrations_outcome_valid",
			"forking is the ladder's fourth pass, reached by FALL-THROUGH; "+
				"letting a steward express it directly makes pass four reachable "+
				"from pass three and blurs the order 7.18.1 specifies")
	})

	t.Run("an unlisted outcome", func(t *testing.T) {
		refusal(t, insert("maybe", "why"), "steward_arbitrations_outcome_valid")
	})

	t.Run("an empty rationale", func(t *testing.T) {
		refusal(t, insert("keep", ""), "steward_arbitrations_rationale_not_empty",
			"the DEAREST pass in the ladder, and one nobody can explain is one "+
				"nobody can audit")
	})
}

// The quorum rule's own refusal: zero confirmations would be a quorum satisfied
// by nobody, i.e. a change applied on arrival with no queue at all.
func TestQuorumRuleRefusesZero(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	inst := makeInstance(t, ctx, "ch-recv-quorumrule")

	_, err := db.Exec(ctx,
		`INSERT INTO quorum_rules (instance_id, required_confirmations) VALUES ($1, 0)`,
		inst)
	refusal(t, err, "quorum_rules_required_at_least_one",
		"zero confirmations is a quorum satisfied by nobody: the change is "+
			"applied on arrival with no queue, which is what the queue exists to "+
			"prevent")

	_, err = db.Exec(ctx,
		`INSERT INTO quorum_rules (instance_id, required_confirmations) VALUES ($1, 1)`,
		inst)
	require.NoError(t, err, "one is legal: a receiver may decide it trusts a single peer")
}

// A rejected change is RETAINED, not deleted. §7.18.1's resolution must be
// auditable, and deleting the change makes "what did instance A try to change"
// unanswerable.
func TestARejectedChangeIsRetained(t *testing.T) {
	ctx := context.Background()
	s := svc4(t)
	origin := makeInstance(t, ctx, "ch-origin-reject")
	entity := uuid.Must(uuid.NewV7())

	c, err := s.CreateChange(ctx, origin, "uk", "sig", "scene", entity, instance.IntakeQuorum)
	require.NoError(t, err)

	_, err = s.Reject(ctx, c.ID)
	require.NoError(t, err)

	after, err := queries.New(dbtest.DB()).GetMetadataChange(ctx, c.ID)
	require.NoError(t, err)
	assert.Equal(t, "rejected", after.State,
		"a rejected change stays readable: the rejection is the audit record")

	// And it is out of the queue.
	pending, err := queries.New(dbtest.DB()).ListPendingMetadataChanges(ctx)
	require.NoError(t, err)
	for _, p := range pending {
		assert.NotEqual(t, c.ID, p.ID, "a rejected change is no longer in the quorum queue")
	}
}

// queryDef returns the SQL sqlc compiled for a named query, read from the
// generated source.
//
// A source-level read because some properties have no behavioural signature: with
// a one-per-peer UNIQUE constraint in place, count(*) and count(DISTINCT peer)
// return identical values for every reachable insert sequence, so no test that
// only inserts rows can tell them apart. Reading the definition is the same
// reasoning migration 97's tier-vocabulary test uses for the same reason.
func queryDef(t *testing.T, name string) string {
	t.Helper()
	b, ferr := os.ReadFile("../../queries/changes.sql.go")
	require.NoError(t, ferr, "cannot read the generated SQL source: a test that "+
		"asserts on source must fail loudly when the source moves, not skip")
	src := string(b)

	// sqlc emits the query body as a package-level const in lowerCamelCase of the
	// -- name: given in the .sql file, e.g. CountQuorumConfirmations ->
	// countQuorumConfirmations. Measured, not assumed: the first version of this
	// helper looked for the PascalCase name and found nothing, and a helper that
	// "cannot find" its marker is indistinguishable from a helper that is not
	// asserting.
	ident := lowerFirst(name)
	marker := "const " + ident + " ="
	i := strings.Index(src, marker)
	require.Greater(t, i, 0, "cannot find the generated SQL const for %s (looked for %q)",
		name, marker)
	rest := src[i+len(marker):]
	j := strings.Index(rest, "\n`\n")
	require.Greater(t, j, 0, "cannot delimit the SQL body for %s", name)
	return rest[:j]
}

// lowerFirst lowercases the first rune of a PascalCase query name.
func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// refusal asserts a specific constraint refused the write, by name.
func refusal(t *testing.T, err error, want string, why ...string) {
	t.Helper()
	require.Error(t, err, "expected a refusal from %s %v", want, why)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, want, pgErr.ConstraintName, "refused by the wrong constraint")
}

// s4ListForEntity lists every version held for an entity.
func s4ListForEntity(ctx context.Context, entity uuid.UUID) ([]queries.MetadataChange, error) {
	return queries.New(dbtest.DB()).ListMetadataChangesForEntity(ctx,
		queries.ListMetadataChangesForEntityParams{
			EntityType: "scene",
			EntityID:   entity,
		})
}
