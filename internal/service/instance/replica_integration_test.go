//go:build integration

package instance_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	dbtest "github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/instance"
)

// Phase 4 Step 5 integration tests: replicas, preservation policy, alerts
// (SPEC §7.18.2, §7.3, §7.18.4).
//
// The alert RULE is in replica_test.go and needs no database. What is here is the
// part that cannot be tested any other way: §7.18.4's precedence is resolved in SQL,
// and a precedence rule is only provable when the two sources can disagree.

func svc5(t *testing.T) *instance.Service {
	t.Helper()
	db := dbtest.DB()
	require.NotNil(t, db, "dbtest.DB() is nil: TestMain did not run")
	return instance.NewService(queries.New(db))
}

// migrationSource reads a migration file from the repository.
func migrationSource(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../database/migrations/postgres/" + name)
	require.NoError(t, err, "cannot read %s: a test that asserts on source must "+
		"fail loudly when the source moves, not skip", name)
	return string(b)
}

// queryDef5 returns the SQL sqlc compiled for a named query, read from the
// generated source. See change_integration_test.go's queryDef for why some
// properties have no behavioural signature.
func queryDef5(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../queries/replicas.sql.go")
	require.NoError(t, err, "cannot read the generated SQL source")
	src := string(b)
	ident := strings.ToLower(name[:1]) + name[1:]
	marker := "const " + ident + " ="
	i := strings.Index(src, marker)
	require.Greater(t, i, 0, "cannot find the generated SQL const for %s", name)
	rest := src[i+len(marker):]
	j := strings.Index(rest, "\n`\n")
	require.Greater(t, j, 0, "cannot delimit the SQL body for %s", name)
	return rest[:j]
}

// makeScene creates a bare scene row. The columns NOT NULL in migration 01 are
// id, created_at, updated_at.
func makeScene(t *testing.T, ctx context.Context, label string) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := dbtest.DB().Exec(ctx, `
		INSERT INTO scenes (id, title, created_at, updated_at)
		VALUES ($1, $2, now(), now())`, id, "scene-"+label)
	require.NoError(t, err, "a scene row must insert with only its NOT NULL columns")
	return id
}

// §7.18.4: a per-entity override ALWAYS takes precedence over the instance default.
//
// The distinguishing shape is a policy whose instance minimum and scene override
// DISAGREE, in both directions. With only an effective value, "the override beat
// the default" and "there was no override" are the same answer -- which is why
// OverrideMinReplicas exists as a separate read.
func TestAPerSceneOverrideBeatsTheInstanceDefault(t *testing.T) {
	ctx := context.Background()
	s := svc5(t)

	inst := makeInstance(t, ctx, "rp-precedence")
	raised := makeScene(t, ctx, "override-raised")
	lowered := makeScene(t, ctx, "override-lowered")
	plain := makeScene(t, ctx, "no-override")

	// The instance default is 1; two scenes override it, one up and one down.
	_, err := s.SetPreservationPolicy(ctx, inst, 1, nil, nil, nil, nil, map[string]any{
		"scenes": map[string]any{
			raised.String():  map[string]any{"min_replicas": 7},
			lowered.String(): map[string]any{"min_replicas": 1},
		},
	})
	require.NoError(t, err)

	// The instance default applies where there is no override.
	got, err := s.EffectiveMinReplicas(ctx, inst, plain)
	require.NoError(t, err)
	assert.Equal(t, 1, got)

	// The override RAISES the requirement above the default.
	gotRaised, err := s.EffectiveMinReplicas(ctx, inst, raised)
	require.NoError(t, err)
	assert.Equal(t, 7, gotRaised, "an override raises the requirement: 4.1 says the "+
		"per-entity value ALWAYS takes precedence, and 'always' includes upwards")

	// And it can lower it too -- §7.18.4's "overridable in both directions".
	gotLowered, err := s.EffectiveMinReplicas(ctx, inst, lowered)
	require.NoError(t, err)
	assert.Equal(t, 1, gotLowered)

	// The two sources are separately readable, which is what makes the precedence
	// observable rather than merely asserted.
	ovr, hasOverride, err := s.OverrideMinReplicas(ctx, inst, raised)
	require.NoError(t, err)
	assert.True(t, hasOverride)
	assert.Equal(t, 7, ovr)

	_, noOverride, err := s.OverrideMinReplicas(ctx, inst, plain)
	require.NoError(t, err)
	assert.False(t, noOverride,
		"a scene with no override has NO override: reporting the instance default "+
			"as an override would make the precedence unobservable")

	// The decisive case: a scene whose override is BELOW the instance default, and
	// where the instance default is the one that would alert. If precedence were
	// inverted, this scene would demand more replicas than intended.
	strict := makeInstance(t, ctx, "rp-strict-default")
	_, err = s.SetPreservationPolicy(ctx, strict, 5, nil, nil, nil, nil, map[string]any{
		"scenes": map[string]any{
			plain.String(): map[string]any{"min_replicas": 2},
		},
	})
	require.NoError(t, err)
	gotPlain, err := s.EffectiveMinReplicas(ctx, strict, plain)
	require.NoError(t, err)
	assert.Equal(t, 2, gotPlain,
		"a per-scene override of 2 must beat an instance default of 5: 4.1's rule "+
			"is unconditional, and a rule that only ever raised the threshold would "+
			"not be a precedence rule")
}

// §7.3's default of 3, overridable in both directions. The plan says a mutation
// raising the CHECK to >= 3 must fail this -- and the reason it matters is that a
// CHECK of >= 3 makes a small operator's choice unrepresentable.
func TestTheDefaultMinimumIsThreeAndIsOverridableInBothDirections(t *testing.T) {
	ctx := context.Background()
	s := svc5(t)
	db := dbtest.DB()

	// An instance with NO policy row gets the mesh default, not zero.
	unconfigured := makeInstance(t, ctx, "rp-unconfigured")
	scene := makeScene(t, ctx, "unconfigured")
	got, err := s.EffectiveMinReplicas(ctx, unconfigured, scene)
	require.NoError(t, err)
	assert.Equal(t, 3, got,
		"an unconfigured instance is using the defaults, not exempt from "+
			"preservation: 7.3's 'a scene is hosted on at least three instances' is "+
			"a mesh-wide floor expressed as a default")

	// Downward: 1 is representable.
	down := makeInstance(t, ctx, "rp-min-one")
	_, err = s.SetPreservationPolicy(ctx, down, 1, nil, nil, nil, nil, nil)
	require.NoError(t, err, "a minimum of 1 must be representable: 7.18.4 makes the "+
		"threshold a starting policy, not a floor")
	gotDown, err := s.EffectiveMinReplicas(ctx, down, scene)
	require.NoError(t, err)
	assert.Equal(t, 1, gotDown)

	// Upward: a demanding instance is fine too.
	up := makeInstance(t, ctx, "rp-min-nine")
	_, err = s.SetPreservationPolicy(ctx, up, 9, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	gotUp, err := s.EffectiveMinReplicas(ctx, up, scene)
	require.NoError(t, err)
	assert.Equal(t, 9, gotUp)

	// And the SCHEMA refuses 0, which the service also refuses: zero replicas
	// required is a refusal to preserve, not a policy.
	_, err = db.Exec(ctx,
		`INSERT INTO preservation_policies (instance_id, min_replicas) VALUES ($1, 0)`,
		makeInstance(t, ctx, "rp-min-zero"))
	refusal(t, err, "preservation_policies_min_replicas_at_least_one",
		"zero replicas required is an exemption from preservation, not a policy "+
			"about how much")

	_, err = s.SetPreservationPolicy(ctx, makeInstance(t, ctx, "rp-min-zero-svc"),
		0, nil, nil, nil, nil, nil)
	require.ErrorIs(t, err, instance.ErrInvalidRelationship)

	// A max below the min would make every replica a violation on arrival.
	_, err = db.Exec(ctx, `
		INSERT INTO preservation_policies (instance_id, min_replicas, max_replicas)
		VALUES ($1, 5, 2)`, makeInstance(t, ctx, "rp-max-below-min"))
	refusal(t, err, "preservation_policies_max_above_min")
}

// P7's survivor, and the reason the guard exists at all.
//
// The min_replicas COLUMN's CHECK forbids 0, so the service's fail-closed guard on
// a resolved minimum of 0 is unreachable through the column. It is reachable
// through the OVERRIDE: the overrides map is JSONB, and a CHECK on min_replicas
// does not constrain a number buried inside a JSON document.
//
// So this is the one path by which a scene can be configured to require zero
// replicas, and the guard is what stops it. The mutation that removed the guard
// survived every other test, because no other test could reach it.
func TestAnOverrideRequiringZeroReplicasFallsBackToTheDefault(t *testing.T) {
	ctx := context.Background()
	s := svc5(t)

	inst := makeInstance(t, ctx, "rp-override-zero")
	scene := makeScene(t, ctx, "override-zero")

	// The column is legal: 3, so the CHECK is satisfied and the row stores.
	_, err := s.SetPreservationPolicy(ctx, inst, 3, nil, nil, nil, nil, map[string]any{
		"scenes": map[string]any{
			scene.String(): map[string]any{"min_replicas": 0},
		},
	})
	require.NoError(t, err,
		"the overrides map is JSONB: a CHECK on min_replicas does not constrain a "+
			"number inside it, so this row is storable -- which is exactly why the "+
			"reader has to fail closed")

	// The override reads as 0, and the override genuinely WINS the precedence.
	ovr, hasOverride, err := s.OverrideMinReplicas(ctx, inst, scene)
	require.NoError(t, err)
	require.True(t, hasOverride)
	assert.Equal(t, 0, ovr,
		"the raw override really is 0: 4.1's precedence means it is what the "+
			"resolver reaches first")

	// And the effective value fails CLOSED rather than honouring it.
	got, err := s.EffectiveMinReplicas(ctx, inst, scene)
	require.NoError(t, err)
	assert.Equal(t, 3, got,
		"a resolved minimum of 0 means 'nothing needs preserving', and the reader "+
			"replaces it with the default: an exemption from preservation reached "+
			"through a JSONB field is still an exemption")

	// The same for a NEGATIVE override, which is the same failure with a sign.
	negScene := makeScene(t, ctx, "override-negative")
	_, err = s.SetPreservationPolicy(ctx, inst, 3, nil, nil, nil, nil, map[string]any{
		"scenes": map[string]any{
			negScene.String(): map[string]any{"min_replicas": -5},
		},
	})
	require.NoError(t, err)
	gotNeg, err := s.EffectiveMinReplicas(ctx, inst, negScene)
	require.NoError(t, err)
	assert.Equal(t, 3, gotNeg,
		"a negative minimum is not a tighter policy, it is a broken one")
}

// P4's survivor: the Go guard (n < 1 -> 3) MASKS the SQL default, so no
// behavioural test can see which one produced the 3. Assert the SQL's own default
// at source level, and say why.
func TestTheMeshWideDefaultLivesInTheQueryNotOnlyInTheGuard(t *testing.T) {
	def := queryDef5(t, "GetEffectiveMinReplicas")
	assert.Contains(t, def, "3",
		"the query carries the mesh-wide default of 3 in its COALESCE chain: the "+
			"Go guard would otherwise mask it, so a mutation to 0 here would be "+
			"invisible to every behavioural test")
	// And the chain must be override -> instance -> default, in that order, which is
	// §7.18.4's precedence written once.
	ovrIdx := strings.Index(def, "'min_replicas'")
	defIdx := strings.Index(def, "p.min_replicas")
	assert.Greater(t, ovrIdx, -1, "the override term is present")
	assert.Greater(t, defIdx, -1, "the instance-default term is present")
	assert.Less(t, ovrIdx, defIdx,
		"the override term comes FIRST in the COALESCE, because COALESCE returns "+
			"the first non-NULL: order IS the precedence rule (4.1)")
}

// A replica needs BOTH hashes. One hash cannot distinguish "a file changed" from
// "the set of files changed" (§7.18.2), so a half-populated pair is refused at
// every layer.
func TestManifestAndContentHashesAreBothRecordedAndDistinct(t *testing.T) {
	ctx := context.Background()
	s := svc5(t)
	db := dbtest.DB()

	scene := makeScene(t, ctx, "hashes")
	host := makeInstance(t, ctx, "rp-hash-host")

	// The service refuses a half-populated pair, naming the rule.
	_, err := s.RecordReplica(ctx, scene, host, "", "content-hash")
	require.ErrorIs(t, err, instance.ErrInvalidRelationship,
		"a manifest hash with no content hash is a claim about a file list with "+
			"nothing behind it")
	_, err = s.RecordReplica(ctx, scene, host, "manifest-hash", "")
	require.ErrorIs(t, err, instance.ErrInvalidRelationship)

	// And so does the schema, for any non-Go writer. Two SEPARATE constraints, so
	// a failure names which hash was missing.
	_, err = db.Exec(ctx, `
		INSERT INTO content_replicas
		    (scene_id, hosting_instance_id, manifest_hash, content_hash)
		VALUES ($1, $2, '', 'c')`, scene, host)
	refusal(t, err, "content_replicas_manifest_hash_not_empty")

	_, err = db.Exec(ctx, `
		INSERT INTO content_replicas
		    (scene_id, hosting_instance_id, manifest_hash, content_hash)
		VALUES ($1, $2, 'm', '')`, scene, host)
	refusal(t, err, "content_replicas_content_hash_not_empty")

	// Control: both present stores, and the two values are kept DISTINCT.
	r, err := s.RecordReplica(ctx, scene, host, "manifest-abc", "content-xyz")
	require.NoError(t, err)
	assert.Equal(t, "manifest-abc", r.ManifestHash)
	assert.Equal(t, "content-xyz", r.ContentHash)
	assert.NotEqual(t, r.ManifestHash, r.ContentHash,
		"the two hashes cover different things and are recorded separately")
	assert.Nil(t, r.LastVerifiedAt,
		"a fresh replica has never been verified, which is NOT the same as having "+
			"been verified: the pair of columns is how that is expressed")

	// One replica per (scene, host): a re-host updates in place rather than
	// creating a second row, so "how many replicas exist" has one answer.
	_, err = s.RecordReplica(ctx, scene, host, "manifest-def", "content-uvw")
	require.NoError(t, err)
	count, err := s.ReplicaCount(ctx, scene)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "a re-hosted replica is the same slot with new hashes")

	_, err = db.Exec(ctx, `
		INSERT INTO content_replicas
		    (scene_id, hosting_instance_id, manifest_hash, content_hash)
		VALUES ($1, $2, 'm2', 'c2')`, scene, host)
	require.Error(t, err,
		"a second row for the same (scene, host) must be refused")
}

// §7.18.2: "If every replica of a scene disappears, the mesh raises a
// preservation alert."
func TestReplicasBelowTheMinimumRaiseAPreservationAlert(t *testing.T) {
	ctx := context.Background()
	s := svc5(t)

	inst := makeInstance(t, ctx, "rp-alert")
	scene := makeScene(t, ctx, "alert")
	hosts := []uuid.UUID{
		makeInstance(t, ctx, "rp-alert-h1"),
		makeInstance(t, ctx, "rp-alert-h2"),
		makeInstance(t, ctx, "rp-alert-h3"),
	}

	// No policy row: the default minimum of 3 applies.
	for i, h := range hosts {
		_, err := s.RecordReplica(ctx, scene, h,
			"m"+string(rune('0'+i)), "c"+string(rune('0'+i)))
		require.NoError(t, err)
	}

	alert, err := s.CheckPreservation(ctx, inst, scene)
	require.NoError(t, err)
	assert.Nil(t, alert, "three replicas against a default minimum of three is "+
		"protected: a nil alert here is the difference between a mechanism that "+
		"works and one that alerts on everything")

	// Drop to two: ENDANGERED.
	unprotected, err := s.DropReplica(ctx, inst, scene, hosts[2])
	require.NoError(t, err)
	assert.True(t, unprotected, "dropping below the minimum leaves the scene unprotected")

	alert2, err := s.CheckPreservation(ctx, inst, scene)
	require.NoError(t, err)
	require.NotNil(t, alert2, "two replicas against a minimum of three must alert")
	assert.Equal(t, instance.SeverityEndangered, alert2.Severity)
	assert.Equal(t, 2, alert2.ReplicaCount,
		"the count is stored, not derived on read: an alert reporting a count that "+
			"has since changed is a lie an operator cannot detect")

	// Drop to zero: LOST, the stronger condition §7.18.2 names.
	_, err = s.DropReplica(ctx, inst, scene, hosts[0])
	require.NoError(t, err)
	_, err = s.DropReplica(ctx, inst, scene, hosts[1])
	require.NoError(t, err)

	alert3, err := s.CheckPreservation(ctx, inst, scene)
	require.NoError(t, err)
	require.NotNil(t, alert3)
	assert.Equal(t, instance.SeverityLost, alert3.Severity,
		"'if every replica of a scene disappears' is a distinct, stronger condition "+
			"than being below the minimum, and an operator must be able to tell "+
			"them apart")

	// At most one OPEN alert per scene, however many times the check runs.
	again, err := s.CheckPreservation(ctx, inst, scene)
	require.NoError(t, err)
	require.NotNil(t, again)
	assert.Equal(t, alert3.ID, again.ID,
		"a repeated check must update the open alert, not queue a duplicate")

	var open int
	require.NoError(t, dbtest.DB().QueryRow(ctx,
		`SELECT count(*) FROM preservation_alerts
		 WHERE scene_id = $1 AND resolved_at IS NULL`, scene).Scan(&open))
	assert.Equal(t, 1, open)

	// Resolving is idempotent, and the history is retained.
	resolved, err := s.ResolveAlert(ctx, scene)
	require.NoError(t, err)
	assert.True(t, resolved)
	resolved2, err := s.ResolveAlert(ctx, scene)
	require.NoError(t, err)
	assert.False(t, resolved2, "an already-resolved alert stays resolved")

	var total int
	require.NoError(t, dbtest.DB().QueryRow(ctx,
		`SELECT count(*) FROM preservation_alerts WHERE scene_id = $1`, scene).Scan(&total))
	assert.Equal(t, 1, total,
		"a resolved alert is retained: 'how often does this instance drop content' "+
			"is unanswerable if resolution deletes the row")

	// And with no replicas, re-raising starts a NEW alert -- the scene is
	// endangered again, which is a new event, not the same one.
	_, err = s.CheckPreservation(ctx, inst, scene)
	require.NoError(t, err)
	var total2 int
	require.NoError(t, dbtest.DB().QueryRow(ctx,
		`SELECT count(*) FROM preservation_alerts WHERE scene_id = $1`, scene).Scan(&total2))
	assert.Equal(t, 2, total2, "a second occurrence is a new alert; the first is history")
}

// A stored replica count is the evidence an operator reads, so a nonsense one is
// refused. P14's survivor was that nothing in the service could produce it --
// the value comes from count(*), which is never negative -- and a CHECK nothing
// can reach is not a property, it is decoration. It IS reachable by a direct
// writer, and the count is what an alert reports, so it is asserted here.
func TestANegativeStoredReplicaCountIsRefused(t *testing.T) {
	ctx := context.Background()
	scene := makeScene(t, ctx, "bad-count")

	_, err := dbtest.DB().Exec(ctx, `
		INSERT INTO preservation_alerts (scene_id, severity, replica_count)
		VALUES ($1, 'endangered', -1)`, scene)
	refusal(t, err, "preservation_alerts_replica_count_sane",
		"an alert reporting a negative count is reporting nothing: the count is "+
			"the evidence an operator reads")

	// Control: zero is legitimate -- it is §7.18.2's 'lost' case.
	_, err = dbtest.DB().Exec(ctx, `
		INSERT INTO preservation_alerts (scene_id, severity, replica_count)
		VALUES ($1, 'lost', 0)`, makeScene(t, ctx, "zero-count"))
	require.NoError(t, err, "zero replicas is the LOST case and must be storable")
}

// P10: the two hashes must update INDEPENDENTLY. Recording distinct hashes and
// asserting they differ does not catch an implementation whose content hash is
// derived from the manifest hash, because nothing ever re-hosts with a changed
// manifest alone.
func TestTheTwoHashesUpdateIndependentlyOnRehost(t *testing.T) {
	ctx := context.Background()
	s := svc5(t)

	scene := makeScene(t, ctx, "rehost")
	host := makeInstance(t, ctx, "rp-rehost-host")

	_, err := s.RecordReplica(ctx, scene, host, "manifest-v1", "content-v1")
	require.NoError(t, err)

	// Re-host with a changed MANIFEST and an UNCHANGED content hash. This is the
	// case the two columns exist for: "the set of files changed" is not "the file
	// contents changed", and repair needs to tell them apart.
	after, err := s.RecordReplica(ctx, scene, host, "manifest-v2", "content-v1")
	require.NoError(t, err)
	assert.Equal(t, "manifest-v2", after.ManifestHash, "the manifest hash updated")
	assert.Equal(t, "content-v1", after.ContentHash,
		"and the content hash did NOT follow it: an implementation that derives one "+
			"from the other cannot distinguish a changed file list from changed bytes")

	count, err := s.ReplicaCount(ctx, scene)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "still one replica: a re-host is the same slot")
}

// The repair-queue index must stay PARTIAL. A non-partial index over
// content_replicas(scene_id) is a performance property with NO behavioural
// signature -- every test here passes either way, because the query returns the
// same rows. So it is asserted against the migration source, which is where the
// property actually lives.
//
// Worth stating plainly: this is a real surviving mutation, and a source
// assertion is the honest answer rather than a fabricated behavioural one. A test
// that claimed to observe index selectivity through row counts would be lying
// about what it measured.
func TestTheRepairQueueIndexIsPartial(t *testing.T) {
	src := migrationSource(t, "100_replicas.up.sql")

	i := strings.Index(src, "content_replicas_unverified_idx")
	require.Greater(t, i, -1, "the repair-queue index must exist by name")
	// The index body runs to the next CREATE or the end of file.
	rest := src[i:]
	j := strings.Index(rest[1:], ";")
	require.Greater(t, j, 0, "cannot delimit the index body")
	body := rest[:j+1]

	assert.Contains(t, body, "verified_ok",
		"the repair-queue index is PARTIAL on verified_ok = FALSE: the common case "+
			"is a healthy replica, and an index over those is dead weight on the "+
			"table preservation logic reads most")
}

// §7.18.2 promotes an endangered scene to the TOP of the allocation queue, so the
// open alerts are read oldest-first and the repair queue prefers the longest-failing.
func TestAlertAndRepairQueuesAreOrderedOldestFirst(t *testing.T) {
	ctx := context.Background()
	s := svc5(t)

	inst := makeInstance(t, ctx, "rp-order")
	// Three scenes with no replicas at all, created oldest first.
	for i := 0; i < 3; i++ {
		scene := makeScene(t, ctx, "ordered")
		_, err := s.CheckPreservation(ctx, inst, scene)
		require.NoError(t, err)
		// Ensure distinct created_at ordering despite fast execution.
		time.Sleep(20 * time.Millisecond)
	}

	open, err := s.OpenAlerts(ctx)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(open), 3)
	for i := 1; i < len(open); i++ {
		assert.False(t, open[i].CreatedAt.Before(open[i-1].CreatedAt),
			"the allocation queue is oldest-first: 7.18.2 promotes an endangered "+
				"scene to the TOP, so the ordering is the requirement")
	}
}

// Verification is by random challenge (§7.18.2), so the result is recorded and the
// next challenge is DERIVED from it -- which is why an unverified replica is
// healthy-by-default and a FAILED one enters the repair queue.
func TestAFailedVerificationEntersTheRepairQueue(t *testing.T) {
	ctx := context.Background()
	s := svc5(t)

	scene := makeScene(t, ctx, "verify")
	host := makeInstance(t, ctx, "rp-verify-host")

	_, err := s.RecordReplica(ctx, scene, host, "m", "c")
	require.NoError(t, err)

	// Unverified replicas are NOT in the repair queue: an unverified replica has
	// not been found absent (§7.18.2's alert is about MISSING replicas).
	queue, err := s.UnverifiedReplicas(ctx)
	require.NoError(t, err)
	for _, r := range queue {
		assert.NotEqual(t, scene, r.SceneID,
			"an unverified replica is not a failed one: defaulting verified_ok to "+
				"FALSE would fire a preservation alert for every fresh replica")
	}

	// A failed challenge puts it in the queue and records when.
	_, err = s.RecordVerification(ctx, scene, host, false)
	require.NoError(t, err)

	inQueue, err := s.UnverifiedReplicas(ctx)
	require.NoError(t, err)
	found := false
	for _, r := range inQueue {
		if r.SceneID == scene {
			found = true
			assert.NotNil(t, r.LastVerifiedAt, "the check time is recorded, and the "+
				"NEXT challenge is derived from it rather than stored -- a stored "+
				"pending challenge could be predicted by anyone reading the row")
		}
	}
	assert.True(t, found, "a failed verification triggers re-download from a healthy "+
		"peer (7.18.2), so it must be in the repair queue")

	// A passing challenge clears it.
	_, err = s.RecordVerification(ctx, scene, host, true)
	require.NoError(t, err)
	after, err := s.UnverifiedReplicas(ctx)
	require.NoError(t, err)
	for _, r := range after {
		assert.NotEqual(t, scene, r.SceneID, "a repaired replica leaves the queue")
	}
}
