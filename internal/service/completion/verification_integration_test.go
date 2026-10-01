//go:build integration

package completion_test

import (
	"context"
	"testing"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/queries"
	"github.com/stashapp/stash-box/internal/service/completion"
)

// Gate 2 against the real database, and the reason the pure test in
// verified_unknown_test.go is not enough on its own.
//
// The pure test proves the ARITHMETIC: that not_publicly_knowable suppresses and
// not_yet_looked does not. It cannot prove that the stored reason code reaches the
// overlay unmangled, that the field is stored under a path the scorer strips
// correctly, or that a REVOKED assertion stops suppressing. All three are read-path
// facts about the database, and all three are the kind of thing that is silently
// wrong in the safe-looking direction.
//
// Every assertion here goes through completion.Service. An earlier phase's survivor
// was a test that ran its own inline copy of a query's SQL and therefore verified its
// own transcription -- deleting the filter from the real query left the suite green.
// These tests call the same methods production calls.
func TestMain(m *testing.M) {
	testutil.TestWithDatabase(m, nil)
}

func q() *queries.Queries {
	return queries.New(testutil.DB())
}

func newCompletion(t *testing.T) *completion.Service {
	t.Helper()
	return completion.NewService(q())
}

// newPerformer inserts a performer with a name and an alias, so the score has a
// non-zero numerator to divide. A performer with only a name scores 0, because `name`
// carries weight 0 by design, and a score of 0 hides every arithmetic change.
func newPerformer(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := q().CreatePerformer(context.Background(), queries.CreatePerformerParams{
		ID:   id,
		Name: "Performer " + id.String(),
	})
	require.NoError(t, err, "creating the performer under test")

	// An alias, so the fixture earns weight. `name` carries weight 0 by design, so a
	// performer with only a name scores 0 -- and a score of 0 hides every arithmetic
	// change, which is how "the suppressed field leaves the denominator" passed
	// vacuously in the first version of this test ("0 is not greater than 0").
	//
	// Direct SQL because there is no CreatePerformerAlias query -- aliases are written
	// by the edit-apply path. The verification below is the important part: it proves
	// the fixture really earns weight, so a silent no-op here cannot leave every
	// assertion in this file passing against a zero numerator.
	_, err = testutil.DB().Exec(context.Background(),
		`INSERT INTO performer_aliases (performer_id, alias) VALUES ($1, $2)`,
		id, "Alias "+id.String())
	require.NoError(t, err, "giving the fixture an alias so it earns weight")
	return id
}

// newUser inserts a user fixture. asserted_by is NOT NULL, so a test that asserts
// anything needs a real user, and the users table has four required columns -- a bare
// {ID:} insert is refused, so all four are supplied.
//
// The name uses the FULL uuid, not a prefix. `users_name_key` is a UNIQUE index, and
// v7 UUIDs from the same millisecond share their leading bytes -- so two fixtures
// naming themselves from [:8] collided, and the second test in the file failed with
// `duplicate key value violates unique constraint "users_name_key"` for a reason that
// had nothing to do with what it was testing.
func newUser(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.Must(uuid.NewV7())
	_, err := q().CreateUser(context.Background(), queries.CreateUserParams{
		ID:           id,
		Name:         "Assertor " + id.String(),
		PasswordHash: "not-a-real-hash",
		Email:        id.String() + "@example.invalid",
		ApiKey:       id.String(),
	})
	require.NoError(t, err, "creating the asserting user")
	return id
}

func assertBirthdate(t *testing.T, s *completion.Service, id uuid.UUID, wantMissing bool) completion.WithVerifications {
	t.Helper()
	got, err := s.PerformerWithVerifications(context.Background(), id)
	require.NoError(t, err)
	if wantMissing {
		assert.Contains(t, got.Missing, completion.FieldBirthdate)
	} else {
		assert.NotContains(t, got.Missing, completion.FieldBirthdate)
	}
	return got
}

// TestTheReasonCodeReachesTheScorerUnmangled is the end-to-end Gate 2: store a
// not_publicly_knowable assertion, and the stored string must suppress. Then store
// not_yet_looked on a fresh performer, and it must not.
//
// Both halves, because "the query filters revoked rows" being the only thing the read
// path does correctly is not a state anyone would design on purpose.
func TestTheReasonCodeReachesTheScorerUnmangled(t *testing.T) {
	s := newCompletion(t)
	user := newUser(t)

	t.Run("not_publicly_knowable suppresses", func(t *testing.T) {
		id := newPerformer(t)
		base, err := s.Performer(context.Background(), id)
		require.NoError(t, err)
		require.Contains(t, base.Missing, completion.FieldBirthdate)
		// The fixture must earn weight, or the comparison below cannot fail: a score of
		// 0 with or without a suppression is still a score of 0.
		require.Greater(t, base.Earned, 0,
			"the fixture earns no weight, so every score comparison in this file is vacuous")

		_, err = s.AssertVerifiedUnknown(context.Background(), mustUUID(t), completion.EntityPerformer,
			id, completion.FieldBirthdate, completion.ReasonNotPubliclyKnowable, user, nil)
		require.NoError(t, err)

		got := assertBirthdate(t, s, id, false)
		assert.Greater(t, got.Score, base.Score, "the suppressed field leaves the denominator")
	})

	t.Run("not_yet_looked does not suppress", func(t *testing.T) {
		id := newPerformer(t)
		_, err := s.AssertVerifiedUnknown(context.Background(), mustUUID(t), completion.EntityPerformer,
			id, completion.FieldBirthdate, completion.ReasonNotYetLooked, user, nil)
		require.NoError(t, err)

		got := assertBirthdate(t, s, id, true)
		assert.NotEmpty(t, got.Assertions, "the assertion is stored and live")
	})
}

// TestARevokedAssertionStopsSuppressing is the read-path fact the pure test cannot
// reach, and the one that matters most: an assertion voted DOWN must go back to
// suppressing nothing. If revocation were ignored, every rejected assertion would
// silently keep suppressing a gap — the instance would report itself complete on
// fields a contributor explicitly got wrong.
func TestARevokedAssertionStopsSuppressing(t *testing.T) {
	s := newCompletion(t)
	user := newUser(t)
	id := newPerformer(t)

	_, err := s.AssertVerifiedUnknown(context.Background(), mustUUID(t), completion.EntityPerformer,
		id, completion.FieldBirthdate, completion.ReasonNotPubliclyKnowable, user, nil)
	require.NoError(t, err)
	assertBirthdate(t, s, id, false)

	require.NoError(t, s.RevokeVerifiedUnknown(context.Background(),
		completion.EntityPerformer, id, completion.FieldBirthdate, user))

	assertBirthdate(t, s, id, true)
	after, err := s.PerformerWithVerifications(context.Background(), id)
	require.NoError(t, err)
	assert.Empty(t, after.Assertions, "a revoked assertion is not a live assertion")

	// And the row is still there — revocation is not deletion.
	var count int
	err = testutil.DB().QueryRow(context.Background(),
		`SELECT count(*) FROM field_verification_state WHERE entity_id = $1`, id).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count, "the assertion survives as history")
}

// TestRevocationIsIdempotent covers a retried consensus apply. A second revoke that
// errored would make the apply path non-idempotent, and "apply twice is safe" is a
// property the edit path depends on when a queue redelivers.
func TestRevocationIsIdempotent(t *testing.T) {
	s := newCompletion(t)
	user := newUser(t)
	id := newPerformer(t)

	_, err := s.AssertVerifiedUnknown(context.Background(), mustUUID(t), completion.EntityPerformer,
		id, completion.FieldBirthdate, completion.ReasonNotPubliclyKnowable, user, nil)
	require.NoError(t, err)

	require.NoError(t, s.RevokeVerifiedUnknown(context.Background(),
		completion.EntityPerformer, id, completion.FieldBirthdate, user))

	// The second call finds nothing live, which is a NORMAL outcome of a redelivered
	// queue message -- so it reports a sentinel the caller can distinguish, rather than
	// either erroring (breaking apply idempotence) or silently succeeding (which would
	// hide a genuine mismatch between what was rejected and what was stored).
	//
	// errors.Is, NOT assert.NotEqual against the sentinel: NotEqual compares by value,
	// and the implementation returns the bare sentinel, so that assertion was asserting
	// "the error is not the sentinel" about an error that IS the sentinel. It was
	// checking the opposite of what its message claimed.
	err = s.RevokeVerifiedUnknown(context.Background(),
		completion.EntityPerformer, id, completion.FieldBirthdate, user)
	assert.ErrorIs(t, err, completion.ErrNoAssertionToRevoke,
		"revoking an already-revoked assertion is a distinguishable no-op")

	// Exactly one revocation FOR THIS ASSERTION. Scoped by the assertion's id, not
	// counted globally: other tests in this package create their own assertions and
	// revocations, so a global count is not this test's business -- and asserting on it
	// made this test fail with "2 is not less than or equal to 1" purely because of
	// test ordering.
	var count int
	err = testutil.DB().QueryRow(context.Background(),
		`SELECT count(*) FROM field_verification_revocation r
		  JOIN field_verification_state v ON v.id = r.verification_id
		 WHERE v.entity_id = $1`, id).Scan(&count)
	require.NoError(t, err)
	assert.Equal(t, 1, count,
		"however many times revocation is called, the assertion has exactly one revocation row")
}

// TestAnAssertionOnAnUnscoredEntityTypeIsInert is the boundary. The schema allows four
// entity types and the scorer knows five; an assertion naming a type the scorer does
// not implement must not reach into a score. It is stored (the schema accepted it) and
// it does nothing (no score consults it).
func TestAnAssertionOnAnUnscoredEntityTypeIsInert(t *testing.T) {
	s := newCompletion(t)
	user := newUser(t)
	id := newPerformer(t)

	_, err := s.AssertVerifiedUnknown(context.Background(), mustUUID(t), completion.EntityScene,
		id, completion.FieldBirthdate, completion.ReasonNotPubliclyKnowable, user, nil)
	require.NoError(t, err)

	// Scored as a performer, the scene-scoped assertion must not suppress anything, and
	// must not even appear in the list.
	//
	// The check is on the FIELD VALUE, not on struct equality: an earlier version
	// compared whole Verification structs, and since the fixture's rows carry a real
	// asserted_at and the literal carried a zero time, the comparison could never be
	// equal and the assertion passed for the wrong reason.
	got := assertBirthdate(t, s, id, true)
	for _, a := range got.Assertions {
		assert.NotEqual(t, completion.FieldBirthdate, a.Field,
			"an assertion scoped to another entity type must not appear in a "+
				"performer's live assertions")
	}
}

// mustUUID returns a fresh UUID.
func mustUUID(t *testing.T) uuid.UUID {
	t.Helper()
	return uuid.Must(uuid.NewV7())
}
