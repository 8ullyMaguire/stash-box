//go:build integration

package fingerprint_test

// Plan gate 6:
//
//	"The fingerprint demand API returns no locator. Call it, assert the response contains a
//	 hash and a count and **no** scene id, user id, or path -- assert by marshalling the
//	 response and checking the field set, not by reading the UI."
//
// "BY MARSHALLING THE RESPONSE AND CHECKING THE FIELD SET" is the instruction and it is the
// part that matters. A test that reads the Demand struct and checks that three fields are
// populated proves the three fields exist; it cannot notice a fourth. Marshalling and
// inspecting the KEY SET is the only assertion that fails when a locator is added -- and
// adding one is exactly the change this gate exists to catch.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/fingerprint"
)

func TestMain(m *testing.M) {
	testutil.TestWithDatabase(m, nil)
}

// newDemandService builds the service with a REAL transaction.
//
// This does NOT use the pass-through the edit package uses
// (internal/service/edit/edit_authority_integration_test.go:380), and the difference matters
// here in a way it does not there. That shortcut is sound for the edit tests because they
// assert AUTHORITY, decided before any write -- but Refresh is a two-statement recompute
// whose whole point is that a reader never sees a half-recomputed board, so a test that ran
// it without a transaction would be asserting the code path and not the property.
//
// createWithTxnFunc is unexported and needs the pool, so the transaction is built here with
// the same shape: pool.Begin, rollback on error or panic, queries.WithTx(tx).
func newDemandService(t *testing.T) *fingerprint.DemandService {
	t.Helper()
	pool := testutil.DB()
	require.NotNil(t, pool, "testutil.DB() is nil; TestWithDatabase did not run")

	q := queries.New(pool)
	withTxn := func(fn func(*queries.Queries) error) (err error) {
		ctx := context.Background()
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() {
			if p := recover(); p != nil {
				_ = tx.Rollback(ctx)
				panic(p)
			} else if err != nil {
				_ = tx.Rollback(ctx)
			}
		}()
		if err = fn(q.WithTx(tx)); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	return fingerprint.NewDemandService(q, withTxn)
}

func newUser(t *testing.T) uuid.UUID {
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

func newScene(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	// scenes has no disambiguation column (01_initial: id, title, details, date, studio_id,
	// created_at, updated_at) and title is nullable, so only the timestamps are required.
	_, err := testutil.DB().Exec(context.Background(), `
		INSERT INTO scenes (id, title, created_at, updated_at)
		VALUES ($1, $2, now(), now())`, id, "scene-"+id.String()[:8])
	require.NoError(t, err)
	return id
}

// submitFingerprint records a submission and returns the fingerprint_id.
//
// The fingerprints row is created explicitly rather than relying on the submission path, so
// the fixture is exactly the two rows the demand aggregate joins and nothing else.
//
// ON CONFLICT DO UPDATE then RETURNING, because `fingerprints` is UNIQUE (hash, algorithm)
// and a second scene submitting the SAME hash is the ordinary case -- it is what a shared
// phash across two scenes looks like. A plain INSERT would fail on the second call, which
// is the fixture breaking rather than the code.
func submitFingerprint(t *testing.T, scene, user uuid.UUID, algorithm, hash string) int32 {
	t.Helper()
	var fingerprintID int32
	require.NoError(t, testutil.DB().QueryRow(context.Background(),
		`INSERT INTO fingerprints (hash, algorithm) VALUES ($1, $2)
		 ON CONFLICT (hash, algorithm) DO UPDATE SET hash = EXCLUDED.hash
		 RETURNING id`, hash, algorithm).Scan(&fingerprintID))
	_, err := testutil.DB().Exec(context.Background(), `
		INSERT INTO scene_fingerprints (fingerprint_id, scene_id, user_id, duration)
		VALUES ($1, $2, $3, 100)`, fingerprintID, scene, user)
	require.NoError(t, err)
	return fingerprintID
}

// TestTheDemandResponseCarriesNoLocator is gate 6.
//
// The assertion is on the MARSHALLED KEY SET, so it fails when a locator is ADDED as well as
// when a required field is missing. That asymmetry is the whole value: the feature is a
// restriction, and a restriction can only be tested by showing the thing it forbids is
// absent.
func TestTheDemandResponseCarriesNoLocator(t *testing.T) {
	ctx := context.Background()
	alice, bob := newUser(t), newUser(t)
	sceneOne, sceneTwo := newScene(t), newScene(t)
	fp := submitFingerprint(t, sceneOne, alice, "PHASH", "9988776655443322")
	submitFingerprint(t, sceneTwo, bob, "PHASH", "9988776655443322")

	svc := newDemandService(t)
	require.NoError(t, svc.Refresh(ctx))

	board, err := svc.List(ctx)
	require.NoError(t, err)
	require.NotEmpty(t, board, "a submitted fingerprint must appear on the board")

	for _, d := range board {
		blob, err := json.Marshal(d)
		require.NoError(t, err)

		var fields map[string]any
		require.NoError(t, json.Unmarshal(blob, &fields))

		// The field set, exactly. Adding a field here is the change this gate exists to
		// catch, so it is asserted as an equality rather than as a list of absences: a
		// "does not contain" assertion would keep passing as fields are added.
		assert.ElementsMatch(t,
			[]string{"FingerprintID", "Algorithm", "Hash", "Holders", "Scenes"},
			keysOf(fields),
			"the demand response must carry exactly the aggregate and nothing else")

		// And the explicit §7A reading, so the intent is legible even if the type is
		// renamed: no scene id, no user id, no path in the bytes.
		raw := string(blob)
		for _, id := range []uuid.UUID{sceneOne, sceneTwo, alice, bob} {
			assert.NotContains(t, raw, id.String(),
				"the demand response must not carry a scene or user id")
		}
		assert.NotContains(t, raw, "path")
		assert.NotContains(t, raw, "Path")
	}

	// The required content is present: a hash and a count.
	target := findByID(t, board, fp)
	assert.Equal(t, "9988776655443322", target.Hash)
	assert.Equal(t, "PHASH", target.Algorithm)
	assert.EqualValues(t, 2, target.Holders, "two distinct people hold a copy")
	assert.EqualValues(t, 2, target.Scenes, "across two of this instance's scenes")
}

// TestHolderCountIsALowerBoundNotACopyCount
//
// §7.24.5: "Distinct fingerprint submitters bounds replicas from below, because one user
// holding three copies contributes the same as one holding one."
//
// The distinction is the feature. A count of submissions would let one account holding
// three copies manufacture the appearance of a widely-endangered file, which is the exact
// misreading that would make the endangered-copy notice (7.24.11) cry wolf.
func TestHolderCountIsALowerBoundNotACopyCount(t *testing.T) {
	ctx := context.Background()
	alice := newUser(t)
	fp := submitFingerprint(t, newScene(t), alice, "PHASH", "1111222233334444")
	submitFingerprint(t, newScene(t), alice, "PHASH", "1111222233334444")
	submitFingerprint(t, newScene(t), alice, "PHASH", "1111222233334444")

	svc := newDemandService(t)
	require.NoError(t, svc.Refresh(ctx))

	d, err := svc.Get(ctx, fp)
	require.NoError(t, err)
	assert.EqualValues(t, 1, d.Holders,
		"one user holding three copies is ONE holder -- this is a lower bound, not a count")
	assert.EqualValues(t, 3, d.Scenes, "the local scene count is still three")
}

// TestTheDemandTableItselfCarriesNoLocator
//
// The service type is not the only boundary that matters: the TABLE is where a locator would
// actually live, and 108's argument for a table over a view is precisely that its column
// list is the boundary. So the column set is asserted from information_schema.
//
// This is the assertion that would catch a future migration adding scene_id "just for
// debugging" -- which is how these tables grow into locators in practice.
func TestTheDemandTableItselfCarriesNoLocator(t *testing.T) {
	var cols []string
	rows, err := testutil.DB().Query(context.Background(),
		`SELECT column_name FROM information_schema.columns
		  WHERE table_name = 'fingerprint_demand' ORDER BY column_name`)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var c string
		require.NoError(t, rows.Scan(&c))
		cols = append(cols, c)
	}
	require.NoError(t, rows.Err())

	assert.ElementsMatch(t,
		[]string{"algorithm", "fingerprint_id", "hash", "holders", "scenes"},
		cols,
		"§7.24.5's boundary is the column list; a locator has nowhere to go")
}

// TestAnUnknownFingerprintIsAnErrorRatherThanZeroHolders
//
// A fingerprint nobody submitted has no demand row, and reporting that as Holders: 0 would
// be indistinguishable from a fingerprint that does not exist. The submitter-facing
// difference matters: one means "ask someone else", the other means "you have the wrong id".
func TestAnUnknownFingerprintIsAnErrorRatherThanZeroHolders(t *testing.T) {
	_, err := newDemandService(t).Get(context.Background(), 987654)
	require.ErrorIs(t, err, fingerprint.ErrUnknownFingerprint)
}

// TestAThresholdBelowOneIsRefused
//
// CountAtLeast(0) would count every fingerprint in the vocabulary, which is a statistic
// about the archive rather than a disclosure about anybody's copies. The floor is the
// guard.
func TestAThresholdBelowOneIsRefused(t *testing.T) {
	svc := newDemandService(t)
	_, err := svc.CountAtLeast(context.Background(), 0)
	require.Error(t, err, "a threshold of 0 discloses the whole vocabulary rather than a demand")

	// The thresholded form itself works, and is genuinely narrower.
	//
	// Counted BEFORE and AFTER rather than asserted as an absolute, because the test
	// database is shared across the package: another test's two-holder fingerprint is on
	// the board too, so "exactly one" would be a claim about test ordering rather than
	// about the query. The difference is the property -- the count must not grow when the
	// bar is raised -- and the difference survives a shared fixture.
	alice, bob := newUser(t), newUser(t)
	widelyHeld := submitFingerprint(t, newScene(t), alice, "PHASH", "5555666677778888")
	submitFingerprint(t, newScene(t), bob, "PHASH", "5555666677778888")
	lonely := submitFingerprint(t, newScene(t), alice, "PHASH", "9999000011112222")

	require.NoError(t, svc.Refresh(context.Background()))
	one, err := svc.CountAtLeast(context.Background(), 1)
	require.NoError(t, err)
	two, err := svc.CountAtLeast(context.Background(), 2)
	require.NoError(t, err)
	assert.Greater(t, one, two, "a higher threshold is a strictly narrower disclosure")
	assert.LessOrEqual(t, two, one)

	// The fixture itself is arranged correctly, asserted per-fingerprint so the claim does
	// not depend on what else is on the board.
	dWide, err := svc.Get(context.Background(), widelyHeld)
	require.NoError(t, err)
	assert.EqualValues(t, 2, dWide.Holders, "this fingerprint is held by two people")
	dLonely, err := svc.Get(context.Background(), lonely)
	require.NoError(t, err)
	assert.EqualValues(t, 1, dLonely.Holders, "and this one by one")
}

// TestARefreshDropsDemandForSubmissionsThatNoLongerExist
//
// A full recompute, not a merge: a fingerprint whose last submission was deleted must leave
// the board, because a demand row for content this instance no longer has a submission for
// is a claim about other people's copies that nothing here supports.
func TestARefreshDropsDemandForSubmissionsThatNoLongerExist(t *testing.T) {
	ctx := context.Background()
	alice := newUser(t)
	fp := submitFingerprint(t, newScene(t), alice, "PHASH", "4444555566667777")

	svc := newDemandService(t)
	require.NoError(t, svc.Refresh(ctx))
	_, err := svc.Get(ctx, fp)
	require.NoError(t, err)

	// Delete the submission the way a scene deletion would.
	_, err = testutil.DB().Exec(ctx,
		`DELETE FROM scene_fingerprints WHERE fingerprint_id = $1`, fp)
	require.NoError(t, err)

	require.NoError(t, svc.Refresh(ctx))
	_, err = svc.Get(ctx, fp)
	require.ErrorIs(t, err, fingerprint.ErrUnknownFingerprint,
		"a fingerprint with no submissions must leave the demand board")
}

func findByID(t *testing.T, board []fingerprint.Demand, id int32) fingerprint.Demand {
	t.Helper()
	for _, d := range board {
		if d.FingerprintID == id {
			return d
		}
	}
	t.Fatalf("fingerprint %d not on the demand board", id)
	return fingerprint.Demand{}
}

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
