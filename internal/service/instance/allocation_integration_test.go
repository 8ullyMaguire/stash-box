//go:build integration

package instance_test

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	dbtest "github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/instance"
)

// Phase 4 Step 6 integration tests: the allocation log and the promotion queue
// (SPEC §7.18.3, §7.18.2).
//
// The scoring is in allocation_test.go and needs no database. What is here is the
// half that cannot be tested any other way: that a placement's stored score and
// stored breakdown are the same fact, and that promotion outranks scoring.

func svc6(t *testing.T) *instance.Service {
	t.Helper()
	db := dbtest.DB()
	require.NotNil(t, db, "dbtest.DB() is nil: TestMain did not run")
	return instance.NewService(queries.New(db))
}

// §7.18.3: "an allocation log is kept so operators can audit and tune what was
// placed and why".
//
// The load-bearing property is that the stored score and the stored breakdown
// AGREE. A caller-supplied score beside a claimed breakdown is two facts that can
// disagree, and a log that cannot be trusted is not tunable — which is the only
// reason §7.18.3 asks for it.
func TestAPlacementStoresItsScoreAndTheBreakdownThatProducedIt(t *testing.T) {
	ctx := context.Background()
	s := svc6(t)

	inst := makeInstance(t, ctx, "alloc-log")
	scene := makeScene(t, ctx, "alloc-log-scene")

	in := instance.AllocationInput{
		SceneID: scene.String(),
		Signals: map[instance.Signal]float64{
			instance.SignalVanguard:            0.8,
			instance.SignalHighTrust:           0.6,
			instance.SignalCompletion:          0.5,
			instance.SignalPreservationUrgency: 0.4,
		},
	}
	// Recomputed here independently, so the assertion is not against the same
	// function that wrote the value.
	want := instance.ScoreAllocation(in, nil)

	p, err := s.Place(ctx, inst, scene, in, nil, "high-trust enjoyment, complete metadata")
	require.NoError(t, err)

	assert.InDelta(t, want.Score, p.Score, 1e-9,
		"the stored score is the computed one: a caller-supplied score beside a "+
			"claimed breakdown would be two facts that could disagree")

	sum := 0.0
	for _, c := range p.Breakdown {
		sum += c
	}
	assert.InDelta(t, p.Score, sum, 1e-9,
		"the stored breakdown accounts for the stored score: an attribution that "+
			"does not sum to the total is a list, not a breakdown")

	for _, sig := range instance.KnownSignals {
		_, ok := p.Breakdown[sig]
		assert.True(t, ok, "signal %q appears in the stored breakdown even at zero", sig)
	}

	assert.Equal(t, "high-trust enjoyment, complete metadata", p.Reason)

	// And the round trip: the breakdown survives the JSON round trip, because a
	// Signal-keyed map does not marshal without conversion and the conversion is
	// where a value gets lost.
	assert.InDelta(t, want.Components[instance.SignalVanguard],
		p.Breakdown[instance.SignalVanguard], 1e-9,
		"a component survives storage unchanged: a lossy round trip would make "+
			"the log untunable, which is the only reason it exists")
}

// An allocation with no stated reason cannot be audited, which is the failure
// §7.18.3's log exists to prevent.
func TestAPlacementRequiresAReason(t *testing.T) {
	ctx := context.Background()
	s := svc6(t)

	inst := makeInstance(t, ctx, "alloc-noreason")
	scene := makeScene(t, ctx, "alloc-noreason-scene")

	_, err := s.Place(ctx, inst, scene, instance.AllocationInput{
		SceneID: scene.String(),
	}, nil, "")
	require.ErrorIs(t, err, instance.ErrInvalidRelationship,
		"7.18.3 keeps the log so operators can tune what was placed and WHY: a "+
			"reasonless allocation is an unauditable one")

	// And the schema refuses it for any non-Go writer.
	_, err = dbtest.DB().Exec(ctx, `
		INSERT INTO storage_allocations
		    (instance_id, scene_id, score, score_breakdown, reason)
		VALUES ($1, $2, 1.0, '{}'::jsonb, '')`,
		inst, scene)
	refusal(t, err, "storage_allocations_reason_not_empty")
}

// A placement is a CURRENT FACT, not an event: one row per (instance, scene), and
// a retried write updates it rather than adding a second describing the same
// placement.
func TestAPlacementIsIdempotentPerInstanceAndScene(t *testing.T) {
	ctx := context.Background()
	s := svc6(t)

	inst := makeInstance(t, ctx, "alloc-idem")
	scene := makeScene(t, ctx, "alloc-idem-scene")

	first, err := s.Place(ctx, inst, scene, instance.AllocationInput{
		SceneID: scene.String(),
		Signals: map[instance.Signal]float64{instance.SignalVanguard: 0.2},
	}, nil, "first placement")
	require.NoError(t, err)

	already, err := s.AlreadyPlaced(ctx, inst, scene)
	require.NoError(t, err)
	assert.True(t, already,
		"the scheduler's idempotence check: allocating content the instance "+
			"already has would consume capacity for nothing")

	// A retry with a better score updates in place.
	second, err := s.Place(ctx, inst, scene, instance.AllocationInput{
		SceneID: scene.String(),
		Signals: map[instance.Signal]float64{instance.SignalVanguard: 0.9},
	}, nil, "rescored after more signals arrived")
	require.NoError(t, err)
	assert.Equal(t, first.ID, second.ID, "the same row is updated")
	assert.Greater(t, second.Score, first.Score)
	assert.Equal(t, "rescored after more signals arrived", second.Reason)

	all, err := s.Placements(ctx, inst)
	require.NoError(t, err)
	count := 0
	for _, p := range all {
		if p.SceneID == scene {
			count++
		}
	}
	assert.Equal(t, 1, count, "one placement per (instance, scene): two rows would "+
		"make both the count and the already-placed check wrong")
}

// §7.18.2: a preservation alert "PROMOTES that scene to the top of every matching
// instance's allocation queue".
//
// Promotion outranks scoring, and the test is built so a score-based promotion
// would fail: the endangered scene scores LOWER than the alternative.
func TestEndangeredContentIsPromotedToTheTopOfTheQueue(t *testing.T) {
	ctx := context.Background()
	s := svc6(t)

	receiver := makeInstance(t, ctx, "alloc-promote-recv")

	// One endangered scene with NO replicas.
	endangered := makeScene(t, ctx, "endangered")
	alert, err := s.CheckPreservation(ctx, receiver, endangered)
	require.NoError(t, err)
	require.NotNil(t, alert, "precondition: the scene is alerted")

	// An alternative that is much more enjoyable AND better curated.
	better := makeScene(t, ctx, "better")

	candidates := []instance.AllocationInput{
		{SceneID: better.String(), Signals: map[instance.Signal]float64{
			instance.SignalVanguard:   1.0,
			instance.SignalCompletion: 1.0,
		}},
		{SceneID: endangered.String(), Signals: map[instance.Signal]float64{
			instance.SignalVanguard: 0.01,
		}},
	}

	queue, err := s.AllocationQueue(ctx, candidates, nil)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(queue), 2)

	assert.Equal(t, endangered, queue[0].SceneID,
		"7.18.2 promotes an endangered scene to the TOP of the queue, and 'top' "+
			"is not 'weighted highly': this scene scores lower than the alternative "+
			"and is still placed first")
	assert.True(t, queue[0].Promoted)
	assert.Contains(t, queue[0].Reason, "7.18.2",
		"and the reason says why, so an operator sees an alert rather than a score")

	// It appears ONCE: promoted here, and not again in the scored remainder.
	seen := 0
	for _, c := range queue {
		if c.SceneID == endangered {
			seen++
		}
	}
	assert.Equal(t, 1, seen, "a promoted scene must not also appear in the scored "+
		"remainder: the scheduler would place it twice")
}

// makeUser creates a user row. users (migration 01) requires name, password_hash,
// email, api_key, last_api_call, created_at, updated_at.
func makeUser(t *testing.T, ctx context.Context, label string) uuid.UUID {
	t.Helper()
	// The label is suffixed with a fresh uuid because users.name, users.email and
	// users.api_key are all UNIQUE, and the test database is shared across the
	// whole package: a fixed name would collide with the previous run's row and
	// the failure would read as a constraint test when it is a fixture collision.
	// (It did, once.)
	uniq := uuid.Must(uuid.NewV7()).String()[:8]
	id := uuid.Must(uuid.NewV7())
	name := "user-" + label + "-" + uniq
	_, err := dbtest.DB().Exec(ctx, `
		INSERT INTO users
		    (id, name, password_hash, email, api_key, last_api_call, created_at, updated_at)
		VALUES ($1, $2, 'x', $3, $4, now(), now(), now())`,
		id, name, name+"@example.invalid", "key-"+name)
	require.NoError(t, err)
	return id
}

// §7.18.3: preferences "enter the scoring as an INPUT RATHER THAN AN OVERRIDE".
//
// The aggregate is a MEAN, and that is the load-bearing part: a sum would let one
// user's preference outweigh the operator's weights, and would make influence
// grow with the user count — both are overrides arriving through the back door.
func TestUserAllocationPreferencesAreAnInputNotAnOverride(t *testing.T) {
	ctx := context.Background()
	s := svc6(t)
	db := dbtest.DB()

	inst := makeInstance(t, ctx, "alloc-prefs")
	// Real user rows: allocation_preferences.user_id is a FK to users(id) on
	// purpose -- unlike reputation_attestations.subject_user_id, a preference is
	// about THIS instance's own allocation, so the user is local and
	// authenticated. A preference from an unidentifiable user would be an
	// unattributable input to the scheduler.
	u1 := makeUser(t, ctx, "alloc-prefs-1")
	u2 := makeUser(t, ctx, "alloc-prefs-2")

	// Two users who both want general-user signals counted more.
	require.NoError(t, s.SetPreference(ctx, u1, inst, map[instance.Signal]float64{
		instance.SignalGeneralUser: 1.0,
	}))
	require.NoError(t, s.SetPreference(ctx, u2, inst, map[instance.Signal]float64{
		instance.SignalGeneralUser: 1.0,
	}))

	agg, err := s.AggregatePreferences(ctx, inst)
	require.NoError(t, err)
	assert.InDelta(t, 1.0, agg[instance.SignalGeneralUser], 1e-9,
		"the aggregate is a MEAN, so two users asking for 1.0 give 1.0 -- with a sum "+
			"they would give 2.0, and influence would grow with the user count")

	// Applied to the operator's weights, the result is still bounded by 1.
	effective := instance.ApplyUserPreferences(nil, agg)
	assert.LessOrEqual(t, effective[instance.SignalGeneralUser], 1.0,
		"an aggregate of preferences still cannot exceed the operator's ceiling")

	// The out-of-range refusal, and the schema's object check.
	err = s.SetPreference(ctx, makeUser(t, ctx, "alloc-prefs-rejected"), inst, map[instance.Signal]float64{
		instance.SignalVanguard: 5.0,
	})
	require.ErrorIs(t, err, instance.ErrInvalidRelationship,
		"a preference above 1 is the override 7.18.3 forbids")

	err = s.SetPreference(ctx, makeUser(t, ctx, "alloc-prefs-negative"), inst, map[instance.Signal]float64{
		instance.SignalVanguard: -1.0,
	})
	require.ErrorIs(t, err, instance.ErrInvalidRelationship,
		"a negative preference is exclusion, not a scoring input")

	_, err = db.Exec(ctx, `
		INSERT INTO allocation_preferences (user_id, instance_id, signal_weights)
		VALUES ($1, $2, '[]'::jsonb)`, u1, inst)
	refusal(t, err, "allocation_preferences_weights_is_object",
		"the weights are a set of named signals; a bare array is a preference about "+
			"nothing in particular")

	// One preference set per (user, instance): revising replaces rather than
	// accumulating, so a user's influence cannot grow with every edit.
	require.NoError(t, s.SetPreference(ctx, u1, inst, map[instance.Signal]float64{
		instance.SignalGeneralUser: 0.2,
	}))
	var rows int
	require.NoError(t, db.QueryRow(ctx,
		`SELECT count(*) FROM allocation_preferences
		 WHERE user_id = $1 AND instance_id = $2`, u1, inst).Scan(&rows))
	assert.Equal(t, 1, rows,
		"a revised preference replaces the old one: accumulating rows would make a "+
			"user's total influence grow with every edit, which is the override "+
			"arriving through the back door")
}

// The score ranking the operator surface reads: "the scheduler is placing X and
// not Y, why".
func TestTopPlacementsRanksByScore(t *testing.T) {
	ctx := context.Background()
	s := svc6(t)

	inst := makeInstance(t, ctx, "alloc-top")
	low := makeScene(t, ctx, "low")
	high := makeScene(t, ctx, "high")

	_, err := s.Place(ctx, inst, low, instance.AllocationInput{
		SceneID: low.String(),
		Signals: map[instance.Signal]float64{instance.SignalVanguard: 0.1},
	}, nil, "barely any signal")
	require.NoError(t, err)
	_, err = s.Place(ctx, inst, high, instance.AllocationInput{
		SceneID: high.String(),
		Signals: map[instance.Signal]float64{
			instance.SignalVanguard:            1.0,
			instance.SignalPreservationUrgency: 0.8,
		},
	}, nil, "strong enjoyment and endangered")
	require.NoError(t, err)

	top, err := s.TopPlacements(ctx, 10)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(top), 2)
	assert.GreaterOrEqual(t, top[0].Score, top[1].Score,
		"the tuning read is ranked by score: the ranking IS the score")
}

// The schema's own refusals for the allocation tables.
func TestAllocationSchemaRefusals(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	inst := makeInstance(t, ctx, "alloc-refusals")
	scene := makeScene(t, ctx, "alloc-refusals-scene")

	t.Run("a breakdown that is not an object", func(t *testing.T) {
		_, err := db.Exec(ctx, `
			INSERT INTO storage_allocations
			    (instance_id, scene_id, score, score_breakdown, reason)
			VALUES ($1, $2, 1.0, '1.0'::jsonb, 'why')`, inst, scene)
		refusal(t, err, "storage_allocations_breakdown_is_object",
			"the breakdown is a set of named signal contributions; a bare number is "+
				"a score nobody can tune")
	})

	t.Run("a NaN or infinite score", func(t *testing.T) {
		// NaN is the interesting one: it compares false against everything, so a
		// NaN score makes the ranking stop being a total order with no error
		// anywhere. 'NaN'::float8 is accepted by Postgres, so the CHECK is the
		// only thing refusing it.
		_, err := db.Exec(ctx, `
			INSERT INTO storage_allocations
			    (instance_id, scene_id, score, score_breakdown, reason)
			VALUES ($1, $2, 'NaN'::float8, '{}'::jsonb, 'why')`, inst, scene)
		require.Error(t, err, "a NaN score must be refused")

		_, err = db.Exec(ctx, `
			INSERT INTO storage_allocations
			    (instance_id, scene_id, score, score_breakdown, reason)
			VALUES ($1, $2, 'Infinity'::float8, '{}'::jsonb, 'why')`, inst, scene)
		require.Error(t, err, "an infinite score must be refused")
	})
}
