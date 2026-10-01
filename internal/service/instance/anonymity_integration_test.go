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

// Phase 4 Step 8 integration tests: personal nodes and anonymity levels (§7.18.5).
//
// The safety default is asserted HERE as well as in anonymity_test.go, because
// §7.18.5's default lives in two places -- the schema's column DEFAULT and the Go
// constant -- and a test that checked only one would pass while the other said
// something different. A new user who got their settings from a raw INSERT would
// get the schema's default; one who got them from SetDefaultAnonymity would get
// the Go one.

// uuidMustV7 is a v7 id. Needed here rather than reusing the one in anonymity_test.go
// because that file is in package `instance` and this one is in `instance_test`: Go
// does not export test helpers between the two.
func uuidMustV7() uuid.UUID { return uuid.Must(uuid.NewV7()) }

// makeAccount creates a user with settings already at §7.18.5's default, i.e. what
// a real new account looks like. Distinct ids every call, because users.name and
// users.email are UNIQUE and the test database is shared.
func makeAccount(t *testing.T, ctx context.Context, label string) uuid.UUID {
	t.Helper()
	u := makeUser(t, ctx, "acct-"+label)
	s := svc8(t)
	_, err := s.SetDefaultAnonymity(ctx, u)
	require.NoError(t, err)
	return u
}

func svc8(t *testing.T) *instance.Service {
	t.Helper()
	return instance.NewService(queries.New(dbtest.DB()))
}

// THE NAMED TEST. The safety default, checked against BOTH the schema and the
// service.
//
//	"THE DEFAULT FOR A NEW USER IS PSEUDONYMOUS WITH NO CONTENT SHARING UNTIL
//	 OPT-IN."
func TestTheDefaultForANewUserIsPseudonymousWithNoContentSharing(t *testing.T) {
	ctx := context.Background()
	s := svc8(t)

	// §7.18.5, capitals in the original:
	//
	//	"THE DEFAULT FOR A NEW USER IS PSEUDONYMOUS WITH NO CONTENT SHARING UNTIL
	//	 OPT-IN."
	//
	// A user who creates an account and does nothing else has, without being asked,
	// chosen to share nothing with the mesh. The default drifting toward "open" or
	// toward sharing is invisible without a test: nothing fails, no error is logged,
	// and the only evidence is a user's content in the mesh that they never agreed
	// to put there.
	user := makeAccount(t, ctx, "default")

	got, err := s.Anonymity(ctx, user)
	require.NoError(t, err)
	assert.Equal(t, string(instance.LevelPseudonymous), got.AnonymityLevel,
		"7.18.5: the default for a new user is pseudonymous")
	assert.False(t, got.ContentSharing,
		"and shares NO content until opt-in: the un-shared state must be what a "+
			"user gets for doing NOTHING, not something they have to notice and turn "+
			"off. A default of true makes sharing the state a user falls into rather "+
			"than one they choose")
	assert.False(t, got.PublishReputationKey,
		"and does not publish their reputation key: 7.18.5 says pseudonymous is "+
			"'account plus signed reputation key' -- the user HAS a key, which is not "+
			"the same as announcing where to find it")
}

// The default lives in TWO places -- the schema's column DEFAULT and the Go constant
// -- because there are two ways a user's settings come to exist. A test that checked
// only one would pass while the other said something different, and a user created by
// the other path would get a different amount of privacy.
func TestTheSchemaAndServiceDefaultsAgree(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()

	var schemaDefault string
	require.NoError(t, db.QueryRow(ctx,
		`SELECT column_default FROM information_schema.columns
		 WHERE table_name = 'anonymity_settings' AND column_name = 'content_sharing'`).Scan(&schemaDefault))

	assert.Equal(t, "false", schemaDefault,
		"the schema's content_sharing default must be false -- 'no content sharing "+
			"until opt-in'. This and DefaultContentSharing in Go are one default "+
			"expressed twice; if they disagree, a user created by one path shares "+
			"more than one created by the other")
	assert.False(t, instance.DefaultContentSharing,
		"and DefaultContentSharing in Go agrees")

	// The opt-in timestamp is NULL on a default row -- no opt-in has happened yet,
	// and the CHECK couples the two.
	user := makeAccount(t, ctx, "default-ts")
	var optIn any
	require.NoError(t, db.QueryRow(ctx,
		`SELECT sharing_opted_in_at FROM anonymity_settings WHERE user_id = $1`, user).Scan(&optIn))
	assert.Nil(t, optIn,
		"a user who has not opted in has no opt-in moment: 'until opt-in' is a "+
			"claim about a time, and inventing one would misdate the consent")
}

// A user who has not chosen anything gets the default, not an error.
//
// Reading must not push every call site into an "if missing, use default" dance,
// because one that forgot would read a user who never chose as having chosen
// nothing -- the opposite of pseudonymous-with-no-sharing.
func TestAUserWithNoSettingsRowGetsTheDefault(t *testing.T) {
	ctx := context.Background()
	s := svc8(t)

	u := makeUser(t, ctx, "never-chose")

	got, err := s.Anonymity(ctx, u)
	require.NoError(t, err,
		"a user with no settings row has chosen NOTHING, and 7.18.5 says what an "+
			"unchosen user gets -- so this is a default, not a failure")
	assert.Equal(t, string(instance.LevelPseudonymous), got.AnonymityLevel)
	assert.False(t, got.ContentSharing,
		"sharing nothing is the safe reading of an absent choice")
	assert.False(t, got.PublishReputationKey)
	assert.Equal(t, u, got.UserID)

	// And the read does not persist it. Reading a default must not create a row, or
	// "has chosen nothing" silently becomes "chose the default at first read".
	var rows int
	require.NoError(t, dbtest.DB().QueryRow(ctx,
		`SELECT count(*) FROM anonymity_settings WHERE user_id = $1`, u).Scan(&rows))
	assert.Equal(t, 0, rows,
		"reading the default does not write it: a row created by a READ would make "+
			"'never chose' indistinguishable from 'chose the default', which is a "+
			"different consent")
}

// The schema refuses an anonymity level outside §7.18.5's three, and an
// anonymous-plus-sharing combination that contradicts the level.
func TestTheSchemaRefusesLevelsOutsideTheSpec(t *testing.T) {
	ctx := context.Background()
	s := svc8(t)
	db := dbtest.DB()

	u := makeUser(t, ctx, "bad-level")

	// The service refuses an unknown level.
	_, err := s.SetAnonymity(ctx, u, instance.AnonymityLevel("anonymous-ish"), false, false)
	require.ErrorIs(t, err, instance.ErrAnonymityLevelUnknown,
		"7.18.5 defines exactly three levels, and an unknown one is not a safe default")

	// The schema refuses it too, for a writer that bypasses the service.
	_, err = db.Exec(ctx,
		`INSERT INTO anonymity_settings (user_id, anonymity_level) VALUES ($1, 'semi-anonymous')`, u)
	refusal(t, err, "anonymity_settings_level_known",
		"a level outside the three 7.18.5 defines is refused by the schema too")

	// And sharing at the anonymous level is refused by the service.
	_, err = s.SetAnonymity(ctx, u, instance.LevelAnonymous, true, false)
	require.Error(t, err, instance.ErrAnonymityLevelUnknown,
		"7.18.5's anonymous level is onion-routed metadata with no account: "+
			"content sharing publishes content in the clear, which contradicts the "+
			"level rather than being a variant of it")

	// And the opt-in timestamp is coupled to the sharing flag: a row claiming to
	// share with no opt-in moment, or claiming no opt-in while sharing.
	_, err = db.Exec(ctx,
		`INSERT INTO anonymity_settings
		     (user_id, anonymity_level, content_sharing, sharing_opted_in_at)
		 VALUES ($1, 'open', TRUE, NULL)`, u)
	refusal(t, err, "anonymity_settings_optin_needs_sharing",
		"sharing without an opt-in timestamp means 'when did they opt in' has no "+
			"answer, and 'until opt-in' is a claim about a moment")
	_, err = db.Exec(ctx,
		`INSERT INTO anonymity_settings
		     (user_id, anonymity_level, content_sharing, sharing_opted_in_at)
		 VALUES ($1, 'open', FALSE, NOW())`, u)
	refusal(t, err, "anonymity_settings_optin_needs_sharing",
		"and an opt-in timestamp while not sharing records a moment that did not "+
			"happen")
}

// Changing a level updates in place and only moves level_changed_at when the LEVEL
// changed -- an unrelated sharing flip must not rewrite "when they chose their level".
func TestChangingAnonymityUpdatesInPlaceAndTracksTheRightMoment(t *testing.T) {
	ctx := context.Background()
	s := svc8(t)
	u := makeAccount(t, ctx, "changing")

	first, err := s.Anonymity(ctx, u)
	require.NoError(t, err)

	// A sharing flip, same level: level_changed_at must NOT move.
	_, err = s.SetAnonymity(ctx, u, instance.LevelPseudonymous, true, false)
	require.NoError(t, err)
	afterShare, err := s.Anonymity(ctx, u)
	require.NoError(t, err)
	assert.Equal(t, first.LevelChangedAt, afterShare.LevelChangedAt,
		"opting into content sharing is not choosing an anonymity level: the "+
			"column that records when the level was chosen must not be rewritten by "+
			"an unrelated change")

	// A level change: level_changed_at MUST move (or at least be >= the old value).
	_, err = s.SetAnonymity(ctx, u, instance.LevelOpen, true, false)
	require.NoError(t, err)
	afterLevel, err := s.Anonymity(ctx, u)
	require.NoError(t, err)
	assert.Equal(t, string(instance.LevelOpen), afterLevel.AnonymityLevel)
	// The column is plain TIMESTAMP (second precision), so a test that changes the
	// level within the same second cannot observe a strictly later value. Asserting
	// .After() would therefore be a flaky test rather than a strict one, and the
	// interesting property -- that a sharing-only flip does NOT move it -- is
	// asserted above with an equality.
	assert.False(t, afterLevel.LevelChangedAt.Before(first.LevelChangedAt),
		"level_changed_at never moves backwards when the level changes")

	// One row per user: the upsert, not an insert-per-change.
	var rows int
	require.NoError(t, dbtest.DB().QueryRow(ctx,
		`SELECT count(*) FROM anonymity_settings WHERE user_id = $1`, u).Scan(&rows))
	assert.Equal(t, 1, rows,
		"changing anonymity updates the one row; accumulating rows would make the "+
			"user's effective level depend on read order")
}

// Discoverability is decided by the stored level, and the anonymous level's users
// do not appear in the federating list.
func TestDiscoverabilityFollowsTheStoredLevel(t *testing.T) {
	ctx := context.Background()
	s := svc8(t)

	anon := makeUser(t, ctx, "discover-anon")
	pseudo := makeUser(t, ctx, "discover-pseudo")
	open := makeUser(t, ctx, "discover-open")

	_, err := s.SetAnonymity(ctx, anon, instance.LevelAnonymous, false, false)
	require.NoError(t, err)
	_, err = s.SetAnonymity(ctx, pseudo, instance.LevelPseudonymous, false, false)
	require.NoError(t, err)
	_, err = s.SetAnonymity(ctx, open, instance.LevelOpen, false, false)
	require.NoError(t, err)

	ok, err := s.Discoverable(ctx, anon)
	require.NoError(t, err)
	assert.False(t, ok, "a fully anonymous user is not discoverable")

	ok, err = s.Discoverable(ctx, pseudo)
	require.NoError(t, err)
	assert.True(t, ok, "a pseudonymous user has an account, which is discoverable")

	ok, err = s.Discoverable(ctx, open)
	require.NoError(t, err)
	assert.True(t, ok)

	// The federating list excludes anonymous users.
	//
	// THROUGH THE SERVICE, and that is the whole point of this test. The earlier
	// version ran its own inline `SELECT ... WHERE anonymity_level <> 'anonymous'`
	// -- a hand-written COPY of the query -- so removing the filter from
	// ListFederatingUsers left the suite green. A test that re-implements the thing
	// it is testing verifies its own transcription, and a mutation against the real
	// query survives it.
	//
	// Found by mutation S7, which is the fourth sweep in a row to end on this shape.
	federating, err := s.FederatingUsers(ctx)
	require.NoError(t, err)

	sawAnon := false
	sawPseudo := false
	for _, u := range federating {
		assert.NotEqual(t, string(instance.LevelAnonymous), u.AnonymityLevel,
			"the federating query must exclude fully anonymous users: a query that "+
				"listed them is a way around the level they chose")
		assert.NotEqual(t, anon, u.UserID,
			"and a fully anonymous user is not in the list at all")
		if u.UserID == pseudo {
			sawPseudo = true
		}
		if u.UserID == anon {
			sawAnon = true
		}
	}
	assert.False(t, sawAnon,
		"a user at the fully anonymous level is discoverable through this query, "+
			"which is the level's entire content")
	assert.True(t, sawPseudo,
		"and a pseudonymous user IS federating, so the query is not simply empty: "+
			"a test that passes because a query returned nothing has verified nothing")
}

// §7.18.5: "may contribute storage to the mesh for reputation".
//
// The two cases are separate: a contribution tied to a scene is a claim about WHY,
// and a general one is not.
func TestStorageContributionsAreTrackedPerUserAndScene(t *testing.T) {
	ctx := context.Background()
	s := svc8(t)

	user := makeAccount(t, ctx, "contributor")
	scene := makeScene(t, ctx, "contrib-scene")
	const gib = int64(1) << 30

	// A general contribution.
	general, err := s.ContributeStorage(ctx, user, 10*gib, uuid.Nil)
	require.NoError(t, err)
	assert.False(t, general.SceneID.Valid,
		"a general contribution has no scene: it is capacity for the mesh, not "+
			"for one scene")

	// A tied contribution.
	tied, err := s.ContributeStorage(ctx, user, 5*gib, scene)
	require.NoError(t, err)
	assert.True(t, tied.SceneID.Valid && tied.SceneID.UUID == scene,
		"a tied contribution records the scene it was given for")

	// Revising is an upsert, not an accumulate: the offer updates in place.
	_, err = s.ContributeStorage(ctx, user, 20*gib, uuid.Nil)
	require.NoError(t, err)
	got, err := s.ContributionFor(ctx, user, uuid.Nil)
	require.NoError(t, err)
	assert.Equal(t, 20*gib, got.BytesOffered,
		"revising a contribution replaces it: accumulating would make the "+
			"contributor's total grow with every edit")

	// The general contribution is findable, which IS NOT DISTINCT FROM in the query
	// is what makes possible -- `= NULL` would find nothing.
	found, err := s.ContributionFor(ctx, user, uuid.Nil)
	require.NoError(t, err)
	require.NotNil(t, found)
	assert.Equal(t, int64(20*gib), found.BytesOffered)

	// Total includes both.
	total, err := s.TotalStorageContributed(ctx)
	require.NoError(t, err)
	assert.GreaterOrEqual(t, total, int64(25*gib),
		"the mesh's total offered capacity sums every contribution")

	// A non-positive contribution is refused.
	_, err = s.ContributeStorage(ctx, user, 0, uuid.Nil)
	require.ErrorIs(t, err, instance.ErrInvalidRelationship,
		"offering zero (or negative) capacity is not a contribution")
	_, err = s.ContributeStorage(ctx, user, -1, uuid.Nil)
	require.ErrorIs(t, err, instance.ErrInvalidRelationship)

	// And the schema refuses it for a direct writer.
	_, err = dbtest.DB().Exec(ctx,
		`INSERT INTO storage_contributions (id, user_id, bytes_offered)
		 VALUES ($1, $2, 0)`, uuidMustV7(), user)
	refusal(t, err, "storage_contributions_bytes_positive")
}

// The tied-contribution list for a scene, ordered by capacity -- §7.18.2's
// preservation question.
func TestContributionsForSceneAreOrderedByCapacity(t *testing.T) {
	ctx := context.Background()
	s := svc8(t)
	scene := makeScene(t, ctx, "backed-scene")
	const gib = int64(1) << 30

	small := makeAccount(t, ctx, "small-backer")
	big := makeAccount(t, ctx, "big-backer")
	_, err := s.ContributeStorage(ctx, small, 1*gib, scene)
	require.NoError(t, err)
	_, err = s.ContributeStorage(ctx, big, 100*gib, scene)
	require.NoError(t, err)

	rows, err := s.ContributionsForScene(ctx, scene)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(rows), 2)
	assert.Equal(t, int64(100*gib), rows[0].BytesOffered,
		"the biggest backer is first: 7.18.2's preservation alerts are about "+
			"capacity, and the capacity is what the list is for")
}
