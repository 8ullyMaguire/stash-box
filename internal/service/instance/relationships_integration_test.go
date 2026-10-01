//go:build integration

package instance_test

import (
	"context"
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

// Phase 4 Step 2 integration tests: revocation, and the properties the schema is
// responsible for.
//
// The plan's own verification for this step is "a revoked peer returns from no
// query, including discovery". These tests are the DB-backed half; the pure tier
// rules are in tier_test.go.
//
// Needs its own TestMain: dbtest.initPostgres drops every table before the tests
// run, so the database cannot be shared with another package in the same binary.

// makeInstance creates an `instances` row and returns its id.
func makeInstance(t *testing.T, ctx context.Context, fingerprint string) uuid.UUID {
	t.Helper()
	db := dbtest.DB()
	require.NotNil(t, db)
	_, err := db.Exec(ctx, `
		INSERT INTO instances (fingerprint, name, public_key, private_key_encrypted)
		VALUES ($1, $2, $3, $4)`,
		fingerprint, "inst-"+fingerprint, "pub-"+fingerprint, "enc-"+fingerprint)
	require.NoError(t, err)
	var id uuid.UUID
	require.NoError(t, db.QueryRow(ctx,
		`SELECT id FROM instances WHERE fingerprint = $1`, fingerprint).Scan(&id))
	return id
}

// makePeer creates a federation_peers row and returns its id. Needed because
// migration 97 references the REGISTRY row, not `instances` — see that file's
// header for why.
func makePeer(t *testing.T, ctx context.Context, instanceID string) uuid.UUID {
	t.Helper()
	db := dbtest.DB()
	require.NotNil(t, db)
	_, err := db.Exec(ctx, `
		INSERT INTO federation_peers (name, base_url, instance_id)
		VALUES ($1, $2, $3)`,
		"peer-"+instanceID, "https://"+instanceID+".example.com", instanceID)
	require.NoError(t, err)
	var id uuid.UUID
	require.NoError(t, db.QueryRow(ctx,
		`SELECT id FROM federation_peers WHERE instance_id = $1`, instanceID).Scan(&id))
	return id
}

// makeRelationship creates a live relationship between local and remotePeer.
func makeRelationship(t *testing.T, ctx context.Context, svc *instance.Service,
	local, remotePeer uuid.UUID, tier instance.Tier) uuid.UUID {
	t.Helper()
	rel, err := svc.Create(ctx, local, remotePeer, tier, "sig-"+string(tier), nil)
	require.NoError(t, err)
	return rel.ID
}

// THE test for this step. Revocation must make a peer invisible to EVERY read,
// and the discovery path — which is where a revocation is most likely to survive,
// because it was written first and tested last — is the one that matters.
func TestARevokedPeerIsInvisibleToEveryQueryIncludingDiscovery(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	require.NotNil(t, db)
	svc := instance.NewService(queries.New(db))

	local := makeInstance(t, ctx, "local-a")
	fullPeer := makePeer(t, ctx, "remote-a")
	discoveryPeer := makePeer(t, ctx, "remote-b")

	fullID := makeRelationship(t, ctx, svc, local, fullPeer, instance.TierFull)
	discoveryID := makeRelationship(t, ctx, svc, local, discoveryPeer, instance.TierDiscovery)

	// Both are visible while live, including through the discovery-tier query.
	live, err := svc.QueryRelationships(ctx, local, nil)
	require.NoError(t, err)
	require.Len(t, live, 2, "both relationships must be visible before revocation")

	discoveryOnly, err := svc.QueryRelationships(ctx, local, []instance.Tier{instance.TierDiscovery})
	require.NoError(t, err)
	require.Len(t, discoveryOnly, 1, "the tier filter must select the discovery peer")

	// Revoke BOTH, through the service, the way an operator would.
	require.NoError(t, svc.Revoke(ctx, fullID))
	require.NoError(t, svc.Revoke(ctx, discoveryID))

	// The unfiltered read: empty.
	after, err := svc.QueryRelationships(ctx, local, nil)
	require.NoError(t, err)
	assert.Empty(t, after,
		"a revoked peer must not be returned by the sanctioned read")

	// The DISCOVERY path specifically: this is the read that is written first,
	// tested last, and most likely to have been given its own filter and then
	// forgotten when revocation was added to the other one.
	afterDiscovery, err := svc.QueryRelationships(ctx, local, []instance.Tier{instance.TierDiscovery})
	require.NoError(t, err)
	assert.Empty(t, afterDiscovery,
		"revocation must not be bypassed by the discovery path, which is the "+
			"path a downgrade is most likely to survive in")

	// The row is still there: revocation is not deletion, because an audit of who
	// was ever peered needs the revoked rows to still exist (SPEC §7.17.3).
	var n int
	require.NoError(t, db.QueryRow(ctx,
		`SELECT count(*) FROM peer_relationships WHERE id = $1`, fullID).Scan(&n))
	assert.Equal(t, 1, n,
		"a revoked relationship must be RETAINED, not deleted: §7.17.3 makes it "+
			"revocable and auditable")
}

// Revoking twice must not move the timestamp. An audit of when peering ended must
// not be rewritable by a retry, which is the failure an idempotent-looking
// `revoked_at = now()` would introduce.
func TestRevokingTwiceKeepsTheFirstRevocationTime(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	require.NotNil(t, db)
	svc := instance.NewService(queries.New(db))

	local := makeInstance(t, ctx, "local-b")
	peer := makePeer(t, ctx, "remote-c")
	id := makeRelationship(t, ctx, svc, local, peer, instance.TierMetadata)

	require.NoError(t, svc.Revoke(ctx, id))

	var first time.Time
	require.NoError(t, db.QueryRow(ctx,
		`SELECT revoked_at FROM peer_relationships WHERE id = $1`, id).Scan(&first))
	require.False(t, first.IsZero())

	// A second revocation must succeed (idempotent) and leave the time alone.
	require.NoError(t, svc.Revoke(ctx, id))

	var second time.Time
	require.NoError(t, db.QueryRow(ctx,
		`SELECT revoked_at FROM peer_relationships WHERE id = $1`, id).Scan(&second))
	assert.Equal(t, first, second,
		"a second Revoke must not move revoked_at: the audit question is when "+
			"peering ENDED, and a retry must not be able to rewrite it")
}

// Tier ordering is a property of the READ ORDER too, not only of TierRank. A
// peering list whose order changes between calls is one nobody can scan, and the
// discovery path depends on a stable order to rank.
func TestRelationshipOrderingIsDeterministicAndCapabilityOrdered(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	require.NotNil(t, db)
	svc := instance.NewService(queries.New(db))

	local := makeInstance(t, ctx, "local-c")
	relay := makePeer(t, ctx, "remote-relay")
	discovery := makePeer(t, ctx, "remote-disc")
	metadata := makePeer(t, ctx, "remote-meta")
	full := makePeer(t, ctx, "remote-full")

	// Created in a deliberately unhelpful order: the read must impose the
	// capability order regardless of insertion order.
	makeRelationship(t, ctx, svc, local, relay, instance.TierRelay)
	makeRelationship(t, ctx, svc, local, discovery, instance.TierDiscovery)
	makeRelationship(t, ctx, svc, local, metadata, instance.TierMetadata)
	makeRelationship(t, ctx, svc, local, full, instance.TierFull)

	got, err := svc.QueryRelationships(ctx, local, nil)
	require.NoError(t, err)
	require.Len(t, got, 4)

	tiers := make([]instance.Tier, 0, len(got))
	for _, r := range got {
		tiers = append(tiers, r.Tier)
	}
	assert.Equal(t,
		[]instance.Tier{instance.TierFull, instance.TierMetadata,
			instance.TierDiscovery, instance.TierRelay},
		tiers,
		"relationships must read in capability order (full, metadata, discovery, "+
			"relay) regardless of insertion order -- SPEC 7.17.3's table order")

	// Same inputs, same order: a second call must agree. Map-iteration or clock
	// order leaking into this list is a real and invisible bug.
	again, err := svc.QueryRelationships(ctx, local, nil)
	require.NoError(t, err)
	require.Len(t, again, len(got))
	for i := range got {
		assert.Equal(t, got[i].ID, again[i].ID,
			"relationship ordering must be deterministic for the same input")
	}
}

// An expired agreement is still a row, and the reader decides whether to honour
// it. Folding expiry into SQL would make "lapsed" and "revoked" the same
// observation, which is the distinction SPEC 7.17.3 needs kept -- so an expired
// relationship IS returned by the read, and Live() is what refuses it.
func TestAnExpiredRelationshipIsReturnedButNotLive(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	require.NotNil(t, db)
	svc := instance.NewService(queries.New(db))

	local := makeInstance(t, ctx, "local-d")
	peer := makePeer(t, ctx, "remote-expired")

	past := time.Now().Add(-24 * time.Hour)
	rel, err := svc.Create(ctx, local, peer, instance.TierFull, "sig", &past)
	require.NoError(t, err)

	// Still returned: expiry is not revocation, and the row exists.
	got, err := svc.QueryRelationships(ctx, local, nil)
	require.NoError(t, err)
	require.Len(t, got, 1,
		"an expired agreement is still a stored relationship; deleting or hiding "+
			"it here would make expiry indistinguishable from revocation")

	assert.False(t, got[0].Live(time.Now()),
		"and it is not in force: an expired handshake grants nothing")
	assert.Equal(t, rel.ID, got[0].ID)
}

// The schema's own refusals. Each names the constraint it expects, because
// require.Error alone cannot tell a tier CHECK from a FK violation from a NOT NULL.
func TestPeerRelationshipSchemaRefusals(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	require.NotNil(t, db)

	local := makeInstance(t, ctx, "local-e")
	peer := makePeer(t, ctx, "remote-e")

	assertConstraint := func(name string, err error, want string) {
		t.Helper()
		require.Error(t, err, "%s: expected a refusal", name)
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr)
		assert.Equal(t, want, pgErr.ConstraintName,
			"%s: refused by the wrong constraint", name)
	}

	t.Run("an unlisted tier", func(t *testing.T) {
		_, err := db.Exec(ctx, `
			INSERT INTO peer_relationships
			    (local_instance_id, remote_instance_id, tier, agreement_signature)
			VALUES ($1, $2, $3, $4)`,
			local, peer, "everything", "sig")
		assertConstraint("unlisted tier", err, "peer_relationships_tier_valid")
	})

	t.Run("a relationship with itself", func(t *testing.T) {
		// A peer id cannot equal an instances id, so the two FKs make this CHECK
		// hard to reach from SQL alone; the pure-Go guard in
		// TestValidateRelationshipRefusesWhatMustNotExist covers the self case.
		// What is asserted here is that the constraint EXISTS in the schema, so a
		// psql session cannot insert a self-relationship that the service refuses.
		var def string
		err := db.QueryRow(ctx, `
			SELECT pg_get_constraintdef(oid) FROM pg_constraint
			WHERE conrelid = 'peer_relationships'::regclass
			  AND conname = 'peer_relationships_not_self'`).Scan(&def)
		require.NoError(t, err, "the not-self CHECK must exist in the schema")
		assert.Contains(t, def, "<>",
			"the not-self CHECK must compare the two instance columns")
	})

	t.Run("the same pair twice", func(t *testing.T) {
		_, err := db.Exec(ctx, `
			INSERT INTO peer_relationships
			    (local_instance_id, remote_instance_id, tier, agreement_signature)
			VALUES ($1, $2, $3, $4)`,
			local, peer, instance.TierFull, "sig-one")
		require.NoError(t, err, "the first relationship must store")

		_, err = db.Exec(ctx, `
			INSERT INTO peer_relationships
			    (local_instance_id, remote_instance_id, tier, agreement_signature)
			VALUES ($1, $2, $3, $4)`,
			local, peer, instance.TierMetadata, "sig-two")
		assertConstraint("duplicate pair", err, "peer_relationships_pair_unique")
	})

	t.Run("a relationship to a peer that does not exist", func(t *testing.T) {
		_, err := db.Exec(ctx, `
			INSERT INTO peer_relationships
			    (local_instance_id, remote_instance_id, tier, agreement_signature)
			VALUES ($1, $2, $3, $4)`,
			local, uuid.Must(uuid.NewV7()), instance.TierFull, "sig")
		require.Error(t, err,
			"a relationship to a peer absent from the registry must not store: "+
				"the FK is what keeps a relationship from outliving the peer it names")
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr)
		assert.Equal(t, "23503", pgErr.SQLState(), "foreign_key_violation")
	})

	t.Run("an unsigned tier", func(t *testing.T) {
		other := makePeer(t, ctx, "remote-unsigned")
		_, err := db.Exec(ctx, `
			INSERT INTO peer_relationships
			    (local_instance_id, remote_instance_id, tier, agreement_signature)
			VALUES ($1, $2, $3, $4)`,
			local, other, instance.TierFull, "")
		assertConstraint("unsigned tier", err, "peer_relationships_signature_not_empty")

		// And the control: a signature of any non-zero length IS accepted, so the
		// CHECK is not simply refusing every write.
		third := makePeer(t, ctx, "remote-signed")
		_, err = db.Exec(ctx, `
			INSERT INTO peer_relationships
			    (local_instance_id, remote_instance_id, tier, agreement_signature)
			VALUES ($1, $2, $3, $4)`,
			local, third, instance.TierFull, "x")
		require.NoError(t, err,
			"a one-character signature must store: the CHECK rejects emptiness, "+
				"not signing")
	})
}
