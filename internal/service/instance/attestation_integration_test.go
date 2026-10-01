//go:build integration

package instance_test

import (
	"context"
	"encoding/json"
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

// Phase 4 Step 3 integration tests: attestations and per-receiver policy
// (SPEC §7.17.2).
//
// The pure honouring rules are in attestation_test.go. These exercise the
// DB-backed paths and the schema's refusals, and they are the only place the
// per-receiver requirement can be shown end to end: one attestation, two
// receivers, two different answers, from two rows.
//
// Shares TestMain with the Step 1 and Step 2 tests in this package.

func svc(t *testing.T) *instance.Service {
	t.Helper()
	db := dbtest.DB()
	require.NotNil(t, db, "dbtest.DB() is nil: TestMain did not run")
	return instance.NewService(queries.New(db))
}

// policyRefusal asserts a specific constraint refused the write, by name. The name
// is the discriminator: require.Error alone cannot tell a CHECK from a NOT NULL
// from an FK, and a test that accepts any error here is testing almost nothing.
func policyRefusal(t *testing.T, err error, wantConstraint string) {
	t.Helper()
	require.Error(t, err, "expected a refusal from %s", wantConstraint)
	var pgErr *pgconn.PgError
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, wantConstraint, pgErr.ConstraintName,
		"refused by the wrong constraint: a different constraint refusing this "+
			"write means the one under test is not proven")
}

// issueInWindow creates an attestation with an explicit issue time, for the case
// where the window must already have lapsed by the time the row is written.
func issueInWindow(t *testing.T, ctx context.Context, s *instance.Service,
	attestor, subjectInst, subjectUser uuid.UUID, events []int64,
	issued, expires time.Time) *instance.Attestation {
	t.Helper()
	db := dbtest.DB()
	raw, err := json.Marshal(instance.Claim{
		Level: 4, ContributionScore: 12340, Vanguard: true,
	})
	require.NoError(t, err)

	var id uuid.UUID
	require.NoError(t, db.QueryRow(ctx, `
		INSERT INTO reputation_attestations
		    (attesting_instance_id, subject_user_id, subject_instance_id,
		     claim, supporting_event_ids, issued_at, expires_at, signature)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		RETURNING id`,
		attestor, subjectUser, subjectInst, raw, events,
		issued, expires, "sig-past").Scan(&id))

	a, err := s.GetAttestation(ctx, id)
	require.NoError(t, err)
	return a
}

// issue creates a live attestation citing the given event ids.
func issue(t *testing.T, ctx context.Context, s *instance.Service,
	attestor, subjectInst, subjectUser uuid.UUID, events []int64,
	expires time.Time) *instance.Attestation {
	t.Helper()
	a, err := s.Issue(ctx, attestor, subjectInst, subjectUser,
		instance.Claim{Level: 4, ContributionScore: 12340, Vanguard: true},
		events, expires, "sig-"+attestor.String())
	require.NoError(t, err)
	return a
}

// §7.17.2's central requirement: "Attestation weight decays and requires
// re-signing, so a lapsed contributor's standing does not persist indefinitely."
// An expired attestation is not honoured even by a receiver that accepts its
// attestor outright.
func TestAnExpiredAttestationIsNotHonoured(t *testing.T) {
	ctx := context.Background()
	s := svc(t)
	now := time.Now()

	receiver := makeInstance(t, ctx, "att-recv-expired")
	attestor := makeInstance(t, ctx, "att-attestor-expired")

	_, err := s.SetPolicy(ctx, receiver, attestor, instance.DecisionAccept, nil,
		"we trust them")
	require.NoError(t, err)

	// Issued in the past so an already-lapsed expiry is storable at all: the
	// schema's reputation_attestations_expires_after_issue check refuses an expiry
	// at or before the (defaulted) issue time, so a "one hour ago" expiry on a
	// row created now is refused by the database before honouring is ever asked.
	// Writing the past expiry directly instead would hit the same constraint, so
	// the row is inserted with both timestamps in the past.
	a := issueInWindow(t, ctx, s, attestor, receiver, uuid.Must(uuid.NewV7()),
		[]int64{1, 2}, now.Add(-2*time.Hour), now.Add(-time.Hour))

	require.False(t, a.Live(now), "precondition: the attestation has lapsed")

	w, err := s.Honour(ctx, receiver, *a, now)
	require.ErrorIs(t, err, instance.ErrAttestationNotHonoured,
		"an expired attestation must not be honoured, even under an accept policy")
	assert.Zero(t, w, "and it must carry no weight")

	// And the schema refuses to even STORE an already-lapsed window, which is the
	// stronger of the two guarantees: the only way to hold an expired attestation
	// is to have issued it before it lapsed.
	var pgErr *pgconn.PgError
	_, err = dbtest.DB().Exec(ctx, `
		INSERT INTO reputation_attestations
		    (attesting_instance_id, subject_user_id, subject_instance_id,
		     claim, supporting_event_ids, issued_at, expires_at, signature)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		attestor, uuid.Must(uuid.NewV7()), receiver,
		[]byte(`{"level":4,"contribution_score":1,"vanguard":false}`),
		[]int64{1}, now, now.Add(-time.Hour), "sig")
	require.ErrorAs(t, err, &pgErr)
	assert.Equal(t, "reputation_attestations_expires_after_issue", pgErr.ConstraintName,
		"an attestation that expired before it was issued must be refused")
}

// §7.17.2: disagreement is a first-class outcome arbitrated by a steward, which
// requires a WITHDRAWN claim to remain visible rather than vanishing.
func TestARevokedAttestationIsNotHonoured(t *testing.T) {
	ctx := context.Background()
	s := svc(t)
	now := time.Now()

	receiver := makeInstance(t, ctx, "att-recv-revoked")
	attestor := makeInstance(t, ctx, "att-attestor-revoked")
	subjectUser := uuid.Must(uuid.NewV7())

	_, err := s.SetPolicy(ctx, receiver, attestor, instance.DecisionAccept, nil,
		"we trust them")
	require.NoError(t, err)

	a := issue(t, ctx, s, attestor, receiver, subjectUser, []int64{7}, now.Add(time.Hour))

	// Live first, so the revocation is what changes the answer.
	w, err := s.Honour(ctx, receiver, *a, now)
	require.NoError(t, err, "precondition: a live attestation under accept weighs 1")
	assert.InDelta(t, 1.0, w, 1e-9)

	require.NoError(t, s.RevokeAttestation(ctx, a.ID))

	after, err := s.GetAttestation(ctx, a.ID)
	require.NoError(t, err)
	require.NotNil(t, after.RevokedAt, "the row must record the withdrawal")

	w, err = s.Honour(ctx, receiver, *after, now)
	require.ErrorIs(t, err, instance.ErrAttestationNotHonoured)
	assert.Zero(t, w)
}

// Revocation is idempotent, so a retry cannot rewrite when the claim was
// withdrawn -- an audit question, same as peer relationships.
func TestRevokingAnAttestationTwiceKeepsTheFirstTime(t *testing.T) {
	ctx := context.Background()
	s := svc(t)

	receiver := makeInstance(t, ctx, "att-recv-idem")
	attestor := makeInstance(t, ctx, "att-attestor-idem")
	a := issue(t, ctx, s, attestor, receiver, uuid.Must(uuid.NewV7()),
		[]int64{1}, time.Now().Add(time.Hour))

	require.NoError(t, s.RevokeAttestation(ctx, a.ID))
	first, err := s.GetAttestation(ctx, a.ID)
	require.NoError(t, err)

	require.NoError(t, s.RevokeAttestation(ctx, a.ID))
	second, err := s.GetAttestation(ctx, a.ID)
	require.NoError(t, err)

	assert.Equal(t, *first.RevokedAt, *second.RevokedAt,
		"a second revocation must not move revoked_at")
}

// THE per-receiver test. §7.17.2: "An instance may accept, weight, or reject an
// attestation according to its trust in the attesting instance. Weighting is the
// mesh's only trust-inheritance mechanism, and it is per-instance policy."
//
// One attestation, three receivers with different trust in the SAME attestor,
// three different weights. Nothing else differs.
func TestAttestationWeightIsPerReceiverPolicy(t *testing.T) {
	ctx := context.Background()
	s := svc(t)
	now := time.Now()

	attestor := makeInstance(t, ctx, "att-attestor-shared")
	subjectInst := makeInstance(t, ctx, "att-subject-shared")
	subjectUser := uuid.Must(uuid.NewV7())

	trusting := makeInstance(t, ctx, "att-recv-trusting")
	wary := makeInstance(t, ctx, "att-recv-wary")
	refusing := makeInstance(t, ctx, "att-recv-refusing")

	a := issue(t, ctx, s, attestor, subjectInst, subjectUser, []int64{11, 12},
		now.Add(time.Hour))

	hi, lo := 0.9, 0.2
	_, err := s.SetPolicy(ctx, trusting, attestor, instance.DecisionWeight, &hi,
		"long track record")
	require.NoError(t, err)
	_, err = s.SetPolicy(ctx, wary, attestor, instance.DecisionWeight, &lo,
		"new instance, provisional")
	require.NoError(t, err)
	_, err = s.SetPolicy(ctx, refusing, attestor, instance.DecisionReject, nil,
		"their users are not ours")
	require.NoError(t, err)

	wTrusting, err := s.Honour(ctx, trusting, *a, now)
	require.NoError(t, err)
	wWary, err := s.Honour(ctx, wary, *a, now)
	require.NoError(t, err)

	assert.InDelta(t, 0.9, wTrusting, 1e-9)
	assert.InDelta(t, 0.2, wWary, 1e-9)
	assert.Greater(t, wTrusting, wWary,
		"two receivers trusting the same attestor differently is the requirement")

	wRefusing, err := s.Honour(ctx, refusing, *a, now)
	require.ErrorIs(t, err, instance.ErrAttestationNotHonoured)
	assert.Zero(t, wRefusing)

	// And the same thing through the subject-facing read.
	gotTrusting, claim, err := s.ClaimFor(ctx, trusting, subjectInst, subjectUser, now)
	require.NoError(t, err)
	assert.InDelta(t, 0.9, gotTrusting, 1e-9)
	assert.Equal(t, 4, claim.Level, "and the claim itself is carried through")

	gotWary, _, err := s.ClaimFor(ctx, wary, subjectInst, subjectUser, now)
	require.NoError(t, err)
	assert.InDelta(t, 0.2, gotWary, 1e-9,
		"the same claim at a second receiver yields a different weight: policy is "+
			"per receiver, not per attestation")
}

// "never automatic": a receiver with no policy row must not honour the
// attestation. An implicit accept would make every instance that can write to this
// database a trusted attestor, which is precisely the escalation §7.17.2 warns
// about.
func TestAnAbsentPolicyIsNotAnImplicitAccept(t *testing.T) {
	ctx := context.Background()
	s := svc(t)
	now := time.Now()

	attestor := makeInstance(t, ctx, "att-attestor-unknown")
	receiver := makeInstance(t, ctx, "att-recv-unknown")
	subjectInst := makeInstance(t, ctx, "att-subject-unknown")

	a := issue(t, ctx, s, attestor, subjectInst, uuid.Must(uuid.NewV7()),
		[]int64{3}, now.Add(time.Hour))

	w, err := s.Honour(ctx, receiver, *a, now)
	require.ErrorIs(t, err, instance.ErrNoPolicy,
		"7.17.2: honouring is 'policy, per-receiver, and never automatic'")
	assert.Zero(t, w)
}

// §7.17.2's hard rule at the schema level: an attestation citing no events is
// refused by the DATABASE, so a psql session cannot produce one.
func TestAnAttestationWithoutSupportingEventsIsRefused(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	s := svc(t)

	attestor := makeInstance(t, ctx, "att-attestor-nocite")
	subjectInst := makeInstance(t, ctx, "att-subject-nocite")

	// The service refuses first, with the dedicated sentinel.
	_, err := s.Issue(ctx, attestor, subjectInst, uuid.Must(uuid.NewV7()),
		instance.Claim{Level: 4}, nil, time.Now().Add(time.Hour), "sig")
	require.ErrorIs(t, err, instance.ErrAttestationWithoutEvents)

	// And so does the schema, by name.
	_, err = db.Exec(ctx, `
		INSERT INTO reputation_attestations
		    (attesting_instance_id, subject_user_id, subject_instance_id,
		     claim, supporting_event_ids, expires_at, signature)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		attestor, uuid.Must(uuid.NewV7()), subjectInst,
		[]byte(`{"level":4,"contribution_score":0,"vanguard":false}`),
		[]int64{}, time.Now().Add(time.Hour), "sig")
	policyRefusal(t, err, "reputation_attestations_must_cite_events")

	// Control: the same insert WITH events stores, so the CHECK is not simply
	// refusing every attestation.
	_, err = db.Exec(ctx, `
		INSERT INTO reputation_attestations
		    (attesting_instance_id, subject_user_id, subject_instance_id,
		     claim, supporting_event_ids, expires_at, signature)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		attestor, uuid.Must(uuid.NewV7()), subjectInst,
		[]byte(`{"level":4,"contribution_score":0,"vanguard":false}`),
		[]int64{42}, time.Now().Add(time.Hour), "sig")
	require.NoError(t, err,
		"an attestation citing events must store: the CHECK rejects an EMPTY "+
			"citation, not citation itself")
}

// The remaining schema refusals, each by constraint name.
func TestAttestationSchemaRefusals(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	require.NotNil(t, db)

	attestor := makeInstance(t, ctx, "att-attestor-refusals")
	subjectInst := makeInstance(t, ctx, "att-subject-refusals")

	insert := func(t *testing.T, claim, events, expires, signature any) error {
		t.Helper()
		_, err := db.Exec(ctx, `
			INSERT INTO reputation_attestations
			    (attesting_instance_id, subject_user_id, subject_instance_id,
			     claim, supporting_event_ids, expires_at, signature)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			attestor, uuid.Must(uuid.NewV7()), subjectInst,
			claim, events, expires, signature)
		return err
	}

	good := []byte(`{"level":4,"contribution_score":1,"vanguard":false}`)

	t.Run("a claim that is not an object", func(t *testing.T) {
		err := insert(t, []byte(`[1,2,3]`), []int64{1},
			time.Now().Add(time.Hour), "sig")
		policyRefusal(t, err, "reputation_attestations_claim_is_object")
	})

	t.Run("expiry at or before issue", func(t *testing.T) {
		now := time.Now()
		err := insert(t, good, []int64{1}, now.Add(-time.Second), "sig")
		policyRefusal(t, err, "reputation_attestations_expires_after_issue")

		// And exactly equal, which a naive `>=` would let through.
		err = insert(t, good, []int64{1}, now, "sig")
		require.Error(t, err, "expires_at == issued_at must be refused")
	})

	t.Run("an empty signature", func(t *testing.T) {
		err := insert(t, good, []int64{1}, time.Now().Add(time.Hour), "")
		policyRefusal(t, err, "reputation_attestations_signature_not_empty")
	})
}

// At most one LIVE attestation per (attestor, subject) -- and history is KEPT,
// which is why this is a partial unique index rather than a table constraint.
// Measured in migration 98's header; asserted here so a future edit to the index
// that loses history is caught.
func TestOneLiveAttestationPerAttestorAndSubjectButHistoryIsKept(t *testing.T) {
	ctx := context.Background()
	s := svc(t)
	now := time.Now()

	attestor := makeInstance(t, ctx, "att-attestor-replace")
	subjectInst := makeInstance(t, ctx, "att-subject-replace")
	subjectUser := uuid.Must(uuid.NewV7())

	first := issue(t, ctx, s, attestor, subjectInst, subjectUser,
		[]int64{1}, now.Add(time.Hour))

	// A second LIVE attestation for the same pair is refused.
	_, err := s.Issue(ctx, attestor, subjectInst, subjectUser,
		instance.Claim{Level: 1}, []int64{2}, now.Add(time.Hour), "sig-2")
	require.Error(t, err, "two live attestations for one (attestor, subject) must be refused")

	// Revoke the first, and a replacement is allowed -- with history intact.
	require.NoError(t, s.RevokeAttestation(ctx, first.ID))

	_, err = s.Issue(ctx, attestor, subjectInst, subjectUser,
		instance.Claim{Level: 1}, []int64{2}, now.Add(time.Hour), "sig-2")
	require.NoError(t, err,
		"after revocation a replacement must be allowed: a receiver must be able "+
			"to see that instance A once claimed level 4 and later replaced it")

	var live, revoked int
	require.NoError(t, dbtest.DB().QueryRow(ctx, `
		SELECT count(*) FILTER (WHERE revoked_at IS NULL),
		       count(*) FILTER (WHERE revoked_at IS NOT NULL)
		FROM reputation_attestations
		WHERE attesting_instance_id = $1 AND subject_instance_id = $2`,
		attestor, subjectInst).Scan(&live, &revoked))

	assert.Equal(t, 1, live, "exactly one live attestation")
	assert.Equal(t, 1, revoked, "and the withdrawn one is retained as history")
}

// A revoked attestation must never be the answer to "what does the mesh believe
// about this user" -- EVEN WHEN ANOTHER ATTESTOR'S LIVE CLAIM ALSO EXISTS.
//
// This is a hole the schema does not close, found by mutation A17: the partial
// unique index is scoped to (attesting_instance, subject), so two DIFFERENT
// attestors may each hold one live attestation for the same subject. The subject
// query filters on the subject alone, so with the `revoked_at IS NULL` filter
// removed it would order by issued_at DESC and can return a WITHDRAWN row from
// one attestor while a live row from another sits beneath it in the ordering. The
// receiver would then honour nothing, and the fix would be to raise the withdrawn
// attestor's policy -- which is the wrong lever entirely.
func TestARevokedAttestationIsNeverTheLiveClaimForASubject(t *testing.T) {
	ctx := context.Background()
	s := svc(t)
	now := time.Now()

	subjectInst := makeInstance(t, ctx, "att-subject-two-attestors")
	subjectUser := uuid.Must(uuid.NewV7())
	receiver := makeInstance(t, ctx, "att-recv-two-attestors")

	// One attestor speaks, and is then withdrawn.
	lapsed := makeInstance(t, ctx, "att-attestor-withdrawn")
	_, err := s.SetPolicy(ctx, receiver, lapsed, instance.DecisionAccept, nil,
		"we used to trust them")
	require.NoError(t, err)

	old := issue(t, ctx, s, lapsed, subjectInst, subjectUser, []int64{1},
		now.Add(time.Hour))
	require.NoError(t, s.RevokeAttestation(ctx, old.ID))

	// A second, unrelated attestor makes a live claim about the same subject.
	current := makeInstance(t, ctx, "att-attestor-current")
	_, err = s.SetPolicy(ctx, receiver, current, instance.DecisionAccept, nil,
		"we trust this one")
	require.NoError(t, err)
	live := issue(t, ctx, s, current, subjectInst, subjectUser, []int64{2},
		now.Add(time.Hour))

	// Force the ordering that exposes the bug: the withdrawn claim is NEWER than
	// the live one, so a query that does not filter revocations returns the
	// withdrawn row. Insert order alone would not be enough -- the assertion has
	// to survive whatever the clock did.
	later := time.Now().Add(time.Minute)
	var id uuid.UUID
	require.NoError(t, dbtest.DB().QueryRow(ctx, `
		UPDATE reputation_attestations SET issued_at = $1 WHERE id = $2 RETURNING id`,
		later, old.ID).Scan(&id))
	require.Equal(t, old.ID, id, "precondition: the withdrawn row is now the newest")

	w, claim, err := s.ClaimFor(ctx, receiver, subjectInst, subjectUser, now)
	require.NoError(t, err,
		"a withdrawn claim from one attestor must not hide a live claim from "+
			"another: the answer here is the live attestor's claim")
	assert.InDelta(t, 1.0, w, 1e-9)
	assert.Equal(t, live.Claim, claim,
		"and it must be the LIVE attestor's claim, not the withdrawn one")
}

// The policy table's own refusals: the weight/decision coupling, the bound, and
// the rationale requirement.
func TestAttestationPolicySchemaRefusals(t *testing.T) {
	ctx := context.Background()
	db := dbtest.DB()
	require.NotNil(t, db)

	receiver := makeInstance(t, ctx, "att-recv-policy")
	attestor := makeInstance(t, ctx, "att-attestor-policy")

	insert := func(decision string, weight any, rationale string) error {
		_, err := db.Exec(ctx, `
			INSERT INTO attestation_policies
			    (receiver_instance_id, attestor_instance_id, decision, weight, rationale)
			VALUES ($1, $2, $3, $4, $5)`,
			receiver, attestor, decision, weight, rationale)
		return err
	}

	t.Run("an unlisted decision", func(t *testing.T) {
		policyRefusal(t, insert("maybe", nil, "why"), "attestation_policies_decision_valid")
	})

	t.Run("a weight above one", func(t *testing.T) {
		err := insert("weight", 4.2, "why")
		require.Error(t, err)
		var pgErr *pgconn.PgError
		require.ErrorAs(t, err, &pgErr)
		assert.Contains(t, []string{
			"attestation_policies_weight_in_range",
			"attestation_policies_weight_only_when_weighting",
		}, pgErr.ConstraintName,
			"a weight above 1 must be refused: a remote claim may never outweigh "+
				"local evidence")
	})

	t.Run("weight without a weight decision", func(t *testing.T) {
		policyRefusal(t, insert("accept", 0.5, "why"),
			"attestation_policies_weight_only_when_weighting")
	})

	t.Run("a weight decision with no weight", func(t *testing.T) {
		policyRefusal(t, insert("weight", nil, "why"),
			"attestation_policies_weight_only_when_weighting")
	})

	t.Run("an empty rationale", func(t *testing.T) {
		policyRefusal(t, insert("reject", nil, ""),
			"attestation_policies_rationale_not_empty")
	})

	t.Run("a policy about ourselves", func(t *testing.T) {
		_, err := db.Exec(ctx, `
			INSERT INTO attestation_policies
			    (receiver_instance_id, attestor_instance_id, decision, rationale)
			VALUES ($1, $2, 'accept', 'why')`, receiver, receiver)
		policyRefusal(t, err, "attestation_policies_not_self")
	})

	t.Run("the service refuses what the schema refuses", func(t *testing.T) {
		s := svc(t)
		hi := 2.0
		_, err := s.SetPolicy(ctx, receiver, attestor, instance.DecisionWeight, &hi, "why")
		require.ErrorIs(t, err, instance.ErrInvalidRelationship)

		_, err = s.SetPolicy(ctx, receiver, attestor, instance.DecisionAccept, nil, "")
		require.ErrorIs(t, err, instance.ErrInvalidRelationship,
			"an unexplained policy is unauditable")

		_, err = s.SetPolicy(ctx, receiver, receiver, instance.DecisionAccept, nil, "why")
		require.ErrorIs(t, err, instance.ErrInvalidRelationship)
	})

	t.Run("a valid policy stores and is readable", func(t *testing.T) {
		lo := 0.5
		p, err := svc(t).SetPolicy(ctx, receiver, attestor,
			instance.DecisionWeight, &lo, "we trust them provisionally")
		require.NoError(t, err)
		assert.Equal(t, instance.DecisionWeight, p.Decision)
		require.NotNil(t, p.Weight)
		assert.InDelta(t, 0.5, *p.Weight, 1e-9)

		policies, err := svc(t).Policies(ctx, receiver)
		require.NoError(t, err)
		assert.NotEmpty(t, policies, "the operator surface must list recorded stances")
	})
}
