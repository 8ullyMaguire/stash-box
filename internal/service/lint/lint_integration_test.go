//go:build integration

package lint_test

// Plan gate 5, and the whole of SPEC §7.24.4's first claim:
//
//	"Lint alias collisions emit quests and never merge. Run the alias-collision detector
//	 over a colliding pair; confirm a quest row and confirm both performers still exist
//	 separately. (Firewall: no auto-merge.)"
//
// The gate is written as the plan writes it — an OBSERVATION a reader can check, because it
// is a firewall, and a firewall asserted rather than observed is a comment. The
// load-bearing assertion is the SECOND one: a quest row exists AND both performers still
// exist. A detector that emitted a quest and also merged the pair would pass any test that
// only checked the quest.

import (
	"context"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/lint"
)

// TestMain boots the harness. Every integration package needs its own: testutil.DB() is
// nil until TestWithDatabase has run, so a package without this panics on first use rather
// than failing with a message.
func TestMain(m *testing.M) {
	testutil.TestWithDatabase(m, nil)
}

func q() *queries.Queries { return queries.New(testutil.DB()) }

// db returns the pool for raw SQL in setup and in the OBSERVATIONS.
//
// The split is deliberate: queries.Queries cannot Exec arbitrary SQL, and the assertions
// this file makes are claims about what the DATABASE holds, so they are asked of the
// database directly rather than through the service that wrote it.
func db() *pgxpool.Pool { return testutil.DB() }

func newLintService() *lint.Service { return lint.NewService(q()) }

func newPerformer(t *testing.T, name string) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := db().Exec(context.Background(), `
		INSERT INTO performers (id, name, disambiguation, created_at, updated_at)
		VALUES ($1, $2, '', now(), now())`, id, name)
	require.NoError(t, err)
	return id
}

func addAlias(t *testing.T, performer uuid.UUID, alias string) {
	t.Helper()
	_, err := db().Exec(context.Background(),
		`INSERT INTO performer_aliases (performer_id, alias) VALUES ($1, $2)`, performer, alias)
	require.NoError(t, err)
}

// newUser makes a user to attribute a claim or dismissal to.
//
// The insert carries every NOT NULL column with no default -- id, name, password_hash,
// email, api_key, last_api_call, created_at, updated_at -- because users predates every
// other table here and the columns are plain `not null` with no defaults. The placeholders
// are honest: this user exists to be an id on a row, and a real hash would imply the test
// exercised authentication, which it does not.
func newUser(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	now := time.Now()
	_, err := db().Exec(context.Background(),
		`INSERT INTO users (id, name, password_hash, email, api_key,
		                    last_api_call, created_at, updated_at)
		 VALUES ($1, $2, 'x', $3, $4, $5, $5, $5)`,
		id, "t-"+id.String(), id.String()+"@example.org", "k-"+id.String(), now)
	require.NoError(t, err)
	return id
}

// performerExists reads the performers table directly, and the indirection is the point:
// "the performer still exists" is a claim about what the DATABASE holds, not about what a
// service returned. A test that asked the detector whether it had left the row alone would
// pass against a detector that lies.
func performerExists(t *testing.T, id uuid.UUID) bool {
	t.Helper()
	var n int
	require.NoError(t, db().QueryRow(context.Background(),
		`SELECT count(*) FROM performers WHERE id = $1`, id).Scan(&n))
	return n == 1
}

func aliasStillPresent(t *testing.T, performer uuid.UUID, alias string) bool {
	t.Helper()
	var n int
	require.NoError(t, db().QueryRow(context.Background(),
		`SELECT count(*) FROM performer_aliases WHERE performer_id = $1 AND alias = $2`,
		performer, alias).Scan(&n))
	return n == 1
}

// findingFor returns the queued finding for a pair, in either order.
func findingFor(t *testing.T, a, b uuid.UUID) *lint.Finding {
	t.Helper()
	open, err := newLintService().Open(context.Background())
	require.NoError(t, err)
	for i := range open {
		if (open[i].EntityID == a && open[i].CollidesWith == b) ||
			(open[i].EntityID == b && open[i].CollidesWith == a) {
			return &open[i]
		}
	}
	return nil
}

// TestAliasCollisionEmitsAQuestAndMergesNothing is gate 5 proper.
func TestAliasCollisionEmitsAQuestAndMergesNothing(t *testing.T) {
	ctx := context.Background()
	alice, bob := newPerformer(t, "Distinct One"), newPerformer(t, "Distinct Two")
	addAlias(t, alice, "The Colliding Name")
	addAlias(t, bob, "The Colliding Name")

	findings, err := newLintService().Detect(ctx, lint.DetectorAliasCollision)
	require.NoError(t, err)
	require.NotEmpty(t, findings, "the colliding pair must produce a finding")

	ours := findingFor(t, alice, bob)
	require.NotNil(t, ours, "the pair (alice, bob) must be queued; open queue: %+v", findings)
	assert.Equal(t, lint.DetectorAliasCollision, ours.Detector)
	assert.Contains(t, ours.Detail, "The Colliding Name",
		"a finding must still explain itself after the data changes underneath it")

	// The quest exists and is claimable work, not a merge.
	require.NoError(t, newLintService().ClaimQuest(ctx, ours.ID, newUser(t)))

	// THE FIREWALL, observed rather than asserted. Both performers still exist...
	assert.True(t, performerExists(t, alice), "the detector must not remove a performer")
	assert.True(t, performerExists(t, bob))
	// ...with their aliases intact...
	assert.True(t, aliasStillPresent(t, alice, "The Colliding Name"))
	assert.True(t, aliasStillPresent(t, bob, "The Colliding Name"))
	// ...and no redirect exists between them, which is exactly what a merge would write.
	//
	// Both directions are counted, because a merge is DIRECTIONAL: source_id collapses
	// into target_id (migration 06), so "alice merged into bob" and "bob merged into
	// alice" are different rows and only one of them would be written by a merge that
	// picked the other side. Counting one direction would pass against a detector that
	// merged the pair the other way round.
	var redirects int
	require.NoError(t, db().QueryRow(ctx, `
		SELECT count(*) FROM performer_redirects
		WHERE (source_id = $1 AND target_id = $2) OR (source_id = $2 AND target_id = $1)`,
		alice, bob).Scan(&redirects))
	assert.Zero(t, redirects, "a detector must never write a redirect; that IS a merge")
}

// TestAliasCollisionIsCaseInsensitive is the trap this feature walks into.
//
// Measured, not assumed: performer_aliases' uniqueness is (performer_id, alias) and it is
// CASE SENSITIVE — migration 01 is plain varchar, no citext, no LOWER() index — while the
// search path normalises with strings.ToLower
// (internal/service/performer/service.go:401). Two rows that differ as bytes are the same
// string to every user looking the performer up.
//
// So this test asserts the DIFFERENCE between two cases that look alike:
//
//   - two performers sharing an alias differing only in case -> a REAL collision, because
//     these are two people the search cannot tell apart;
//   - ONE performer holding an alias twice, differing only in case -> NOT a collision
//     between two entities, because emitting one would ask a curator to merge a performer
//     with themselves.
func TestAliasCollisionIsCaseInsensitive(t *testing.T) {
	ctx := context.Background()
	carol, dave := newPerformer(t, "Case One"), newPerformer(t, "Case Two")
	addAlias(t, carol, "Mixed Case Name")
	addAlias(t, dave, "mixed case name")

	_, err := newLintService().Detect(ctx, lint.DetectorAliasCollision)
	require.NoError(t, err)
	assert.NotNil(t, findingFor(t, carol, dave),
		"a case-differing alias across two performers IS a collision; search cannot tell them apart")

	// The self-collision case, separately: ONE performer, the same alias twice.
	erin := newPerformer(t, "Self Collider")
	addAlias(t, erin, "Self Name")
	addAlias(t, erin, "self name")

	_, err = newLintService().Detect(ctx, lint.DetectorAliasCollision)
	require.NoError(t, err)

	rows, err := q().FindLintQuestsForEntity(ctx, queries.FindLintQuestsForEntityParams{
		EntityType: "performer", EntityID: erin,
	})
	require.NoError(t, err)
	for _, r := range rows {
		assert.NotEqual(t, r.EntityID, r.CollidesWith,
			"a performer cannot collide with itself; that would ask a curator to merge it with itself")
	}
}

// TestAStoredSelfCollisionIsRefusedByTheSchema
//
// The service already filters the self-collision, and a test that only ran the service
// would pass against a service that filtered it. So this writes the row the service would
// have written if it did not, and asks the schema to refuse it. The CHECK is the backstop
// for any future writer that is not this service.
func TestAStoredSelfCollisionIsRefusedByTheSchema(t *testing.T) {
	ctx := context.Background()
	frank := newPerformer(t, "Schema Self")

	_, err := db().Exec(ctx, `
		INSERT INTO lint_quests (id, detector, entity_type, entity_id, collides_with, detail)
		VALUES ($1, 'alias_collision', 'performer', $2, $2, 'self')`,
		uuid.Must(uuid.NewV7()), frank)
	require.Error(t, err, "the schema must refuse a stored self-collision")
	assert.Contains(t, err.Error(), "lint_quests_no_self_collision",
		"the refusal must name the constraint, so a later edit to it is visible")
}

// TestRepeatedDetectionDoesNotQueueTheSameFindingTwice
//
// The detector is meant to run nightly. Without deduplication every run re-emits every
// finding, the table grows without bound, and the queue length stops describing the work.
func TestRepeatedDetectionDoesNotQueueTheSameFindingTwice(t *testing.T) {
	ctx := context.Background()
	eve, frank := newPerformer(t, "Repeat One"), newPerformer(t, "Repeat Two")
	addAlias(t, eve, "Repeated Name")
	addAlias(t, frank, "Repeated Name")

	svc := newLintService()
	first, err := svc.Detect(ctx, lint.DetectorAliasCollision)
	require.NoError(t, err)
	require.NotEmpty(t, first)

	// The id handed back by a re-run must be the id of the row that is actually in the
	// table, or a caller that claimed "finding X" would be claiming an id that does not
	// exist. queue() looks the row back up for exactly this reason.
	second, err := svc.Detect(ctx, lint.DetectorAliasCollision)
	require.NoError(t, err)
	require.NotEmpty(t, second, "the detector still REPORTS the collision on a re-run")

	var n int
	require.NoError(t, db().QueryRow(ctx, `
		SELECT count(*) FROM lint_quests
		WHERE detector = 'alias_collision' AND entity_type = 'performer'
		  AND ((entity_id = $1 AND collides_with = $2) OR (entity_id = $2 AND collides_with = $1))`,
		eve, frank).Scan(&n))
	assert.EqualValues(t, 1, n, "a re-run must not duplicate an open finding")
}

// TestDismissedFindingIsNotReQueued
//
// The other half of dedup. A curator who dismissed a collision said it was not one, and a
// nightly re-run must not put it back in their queue — which is why queueing is
// ON CONFLICT DO NOTHING and not an upsert.
func TestDismissedFindingIsNotReQueued(t *testing.T) {
	ctx := context.Background()
	gina, hank := newPerformer(t, "Dismiss One"), newPerformer(t, "Dismiss Two")
	addAlias(t, gina, "Dismissed Name")
	addAlias(t, hank, "Dismissed Name")

	svc := newLintService()
	_, err := svc.Detect(ctx, lint.DetectorAliasCollision)
	require.NoError(t, err)

	mine := findingFor(t, gina, hank)
	require.NotNil(t, mine)
	require.NoError(t, svc.DismissQuest(ctx, mine.ID, newUser(t)))

	// A re-run must not resurrect it, and it must not reappear in the open queue.
	_, err = svc.Detect(ctx, lint.DetectorAliasCollision)
	require.NoError(t, err)
	assert.Nil(t, findingFor(t, gina, hank),
		"a dismissed collision must not come back in the open queue")

	row, err := q().GetLintQuest(ctx, mine.ID)
	require.NoError(t, err)
	assert.Equal(t, "dismissed", row.Status)

	// And dismissal is not deletion: the judgement has to outlive the run that made it.
	assert.True(t, performerExists(t, gina))
	assert.True(t, performerExists(t, hank))
}

// TestAClaimedFindingCannotBeClaimedAgain
//
// Two curators clicking the same finding at once must produce one claim, not two owners of
// one queue item. The atomicity is in the UPDATE's `status = 'open'` predicate, so this
// asserts the behaviour rather than the query.
func TestAClaimedFindingCannotBeClaimedAgain(t *testing.T) {
	ctx := context.Background()
	ivy, jack := newPerformer(t, "Claim One"), newPerformer(t, "Claim Two")
	addAlias(t, ivy, "Claimed Name")
	addAlias(t, jack, "Claimed Name")

	svc := newLintService()
	_, err := svc.Detect(ctx, lint.DetectorAliasCollision)
	require.NoError(t, err)

	mine := findingFor(t, ivy, jack)
	require.NotNil(t, mine)
	require.NoError(t, svc.ClaimQuest(ctx, mine.ID, newUser(t)))
	require.ErrorIs(t, svc.ClaimQuest(ctx, mine.ID, newUser(t)), lint.ErrNotClaimable,
		"a claimed finding is not claimable by a second curator")
}

// TestAnUnknownDetectorIsAnErrorRatherThanAnEmptyResult
//
// The failure mode this rules out: a typo in a detector name returns zero findings, and a
// nightly validation pass over an import reports "your import is clean" because a query
// that does not exist has no rows. Silence and emptiness must not be the same value.
func TestAnUnknownDetectorIsAnErrorRatherThanAnEmptyResult(t *testing.T) {
	_, err := newLintService().Detect(context.Background(), lint.DetectorName("no_such_detector"))
	require.ErrorIs(t, err, lint.ErrUnknownDetector,
		"an unknown detector must be an error, not an empty result")
}

// TestAnUnimplementedDetectorIsAnErrorRatherThanAnEmptyResult
//
// The four sibling detectors are in the schema's vocabulary and are not built yet. If one
// reported "no findings" instead of an error, a nightly pass would treat a detector that
// does not exist as an archive with no duplicate URLs in it.
func TestAnUnimplementedDetectorIsAnErrorRatherThanAnEmptyResult(t *testing.T) {
	for _, name := range []lint.DetectorName{
		lint.DetectorDuplicateURL,
		lint.DetectorConflictingTags,
		lint.DetectorSceneBeforeStudio,
		lint.DetectorLowResCover,
	} {
		_, err := newLintService().Detect(context.Background(), name)
		require.ErrorIs(t, err, lint.ErrUnknownDetector,
			"declared-but-unimplemented detector %s must be an error", name)
	}
}

// TestTheDetectorVocabularyIsClosedAtTheSchema
//
// The CHECK in the migration is the compile-time guarantee a TEXT column could not give. A
// detector name nobody implemented must be refused by the insert, not stored as a
// detector that will silently never run.
func TestTheDetectorVocabularyIsClosedAtTheSchema(t *testing.T) {
	ctx := context.Background()
	_, err := db().Exec(ctx, `
		INSERT INTO lint_quests (id, detector, entity_type, entity_id, collides_with)
		VALUES ($1, 'invented_detector', 'performer', $2, $3)`,
		uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()), uuid.Must(uuid.NewV7()))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "lint_quests_detector_known",
		"an unimplemented detector name must be refused by the schema")
}
