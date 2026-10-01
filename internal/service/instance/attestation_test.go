package instance

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Phase 4 Step 3 unit tests: the honouring rules of SPEC §7.17.2.
//
// The DB-backed half is attestation_integration_test.go. Nothing here needs a
// database, which is the point of the split.

// at builds a live attestation with the given window.
func at(issued, expires time.Time) Attestation {
	return Attestation{
		ID:                  uuid.Must(uuid.NewV7()),
		AttestingInstanceID: uuid.Must(uuid.NewV7()),
		SubjectUserID:       uuid.Must(uuid.NewV7()),
		SubjectInstanceID:   uuid.Must(uuid.NewV7()),
		Claim:               Claim{Level: 4, ContributionScore: 12340, Vanguard: true},
		SupportingEventIDs:  []int64{1, 2, 3},
		IssuedAt:            issued,
		ExpiresAt:           expires,
		Signature:           "sig",
	}
}

func policy(d Decision, w *float64) *Policy {
	return &Policy{
		ID:        uuid.Must(uuid.NewV7()),
		Receiver:  uuid.Must(uuid.NewV7()),
		Attestor:  uuid.Must(uuid.NewV7()),
		Decision:  d,
		Weight:    w,
		Rationale: "because",
	}
}

func f64(v float64) *float64 { return &v }

// §7.17.2: "attestation weight decays and requires re-signing, so a lapsed
// contributor's standing does not persist indefinitely." That is expiry, and it
// is enforced by the reader rather than by the database — a CHECK cannot ask
// about the current time in a way that stays true as time passes.
func TestAnExpiredAttestationIsNotHonoured(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	a := at(now.Add(-48*time.Hour), now.Add(-time.Hour)) // lapsed an hour ago

	assert.False(t, a.Live(now), "an expired attestation is not in force")

	_, err := a.LiveFor(now, policy(DecisionAccept, nil))
	require.ErrorIs(t, err, ErrAttestationNotHonoured)

	assert.Zero(t, a.EffectiveWeight(now, policy(DecisionAccept, nil)),
		"an expired attestation must carry NO weight at the receiver, even under "+
			"an accept policy: decay is the mechanism 7.17.2 relies on")
}

// A withdrawn claim and an aged-out one are different facts, and §7.17.2's
// disagreement arbitration needs to tell them apart — but the CALLER's answer is
// the same in both cases, so the same sentinel is returned for both. A caller that
// could distinguish them would learn whether a claim was withdrawn or merely
// lapsed, which is information about a remote attestor this receiver has no
// entitlement to.
func TestARevokedAttestationIsNotHonoured(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	revokedAt := now.Add(-time.Minute)

	a := at(now.Add(-time.Hour), now.Add(time.Hour))
	a.RevokedAt = &revokedAt

	assert.False(t, a.Live(now), "a revoked attestation is not in force")

	_, err := a.LiveFor(now, policy(DecisionAccept, nil))
	require.ErrorIs(t, err, ErrAttestationNotHonoured,
		"even an accept policy cannot honour a withdrawn claim")

	assert.Zero(t, a.EffectiveWeight(now, policy(DecisionAccept, nil)))
}

// §7.17.2's hard rule: an attestation carries the recomputed claim PLUS the rows
// to re-derive it. One citing nothing is not a weak claim, it is an unverifiable
// one — and there is no weight at which "we cannot check this" becomes "we checked
// and it did not matter", so it is refused rather than down-weighted.
func TestAnAttestationWithoutSupportingEventsIsRefused(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)

	a := at(now.Add(-time.Hour), now.Add(time.Hour))
	a.SupportingEventIDs = nil

	// Refused with the DEDICATED sentinel, so a caller can tell "unverifiable"
	// from "not permitted" -- collapsing them would hide a malformed attestation
	// behind what looks like ordinary policy.
	_, err := a.LiveFor(now, policy(DecisionAccept, nil))
	require.ErrorIs(t, err, ErrAttestationWithoutEvents)

	// Liveness ALONE reports no error: revocation and expiry are a different
	// question from verifiability, and a caller asking only the first should get
	// the first answer.
	require.True(t, a.Live(now),
		"an attestation citing nothing is not revoked or expired; it is "+
			"unverifiable, which is a separate defect")

	assert.Zero(t, a.EffectiveWeight(now, policy(DecisionAccept, nil)),
		"but it must carry no weight: an unverifiable claim cannot be honoured at "+
			"any weight")
}

// §7.17.2: "An instance may accept, weight, or reject an attestation according to
// its trust in the attesting instance... per-instance policy." The SAME
// attestation, at two receivers with different trust in the same attestor, yields
// different weights. That is the mesh's only trust-inheritance mechanism, and it
// is per receiver by requirement.
func TestAttestationWeightIsPerReceiverPolicy(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	a := at(now.Add(-time.Hour), now.Add(time.Hour))

	trusting := policy(DecisionWeight, f64(0.9))
	wary := policy(DecisionWeight, f64(0.25))
	refusing := policy(DecisionReject, nil)
	fully := policy(DecisionAccept, nil)

	// Same attestation, same instant, four receivers.
	wTrusting := a.EffectiveWeight(now, trusting)
	wWary := a.EffectiveWeight(now, wary)
	wRefusing := a.EffectiveWeight(now, refusing)
	wFully := a.EffectiveWeight(now, fully)

	assert.InDelta(t, 0.9, wTrusting, 1e-9)
	assert.InDelta(t, 0.25, wWary, 1e-9)
	assert.Zero(t, wRefusing, "a rejecting receiver honours nothing")
	assert.InDelta(t, 1.0, wFully, 1e-9)

	assert.Greater(t, wTrusting, wWary,
		"per-receiver policy must actually differ: two receivers trusting the "+
			"same attestor differently is the whole point of 7.17.2's weighting")
	assert.Greater(t, wFully, wTrusting,
		"accept must outweigh any weight<=1 policy, since a weight can never "+
			"exceed accept")
}

// "never automatic" is the load-bearing phrase in §7.17.2. An absent policy must
// NOT become an implicit accept — that would make every instance that can write
// to the database a trusted attestor, which is the escalation path the section
// warns about.
func TestNoPolicyMeansNotHonouredRatherThanImplicitlyAccepted(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	a := at(now.Add(-time.Hour), now.Add(time.Hour))

	_, err := a.LiveFor(now, nil)
	require.ErrorIs(t, err, ErrNoPolicy,
		"an absent policy must be ErrNoPolicy: 7.17.2 requires honouring to be "+
			"'never automatic'")

	assert.Zero(t, a.EffectiveWeight(now, nil),
		"and it must carry no weight")
}

// A remote claim may never outweigh local evidence. The schema bounds policy
// weight at 1, and this re-checks in Go — because this is the value that decides
// whether a remote attestation can outrank a local vote, so it does not rely on
// one layer being intact.
func TestARemoteClaimCanNeverExceedFullWeight(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	a := at(now.Add(-time.Hour), now.Add(time.Hour))

	// A hand-edited or future row claiming an absurd weight.
	greedy := policy(DecisionWeight, f64(4.2))
	assert.InDelta(t, 1.0, a.EffectiveWeight(now, greedy), 1e-9,
		"a weight above 1 must be clamped, not honoured: a remote attestation "+
			"outranking local evidence is the failure 7.17.2's weighting must "+
			"make impossible")

	// And a non-positive weight is not an implicit accept either — it is treated
	// as no weight at all, because `reject` is what expresses refusal.
	nonPositive := policy(DecisionWeight, f64(0))
	assert.Zero(t, a.EffectiveWeight(now, nonPositive),
		"a zero weight must not become an accept: refusal is the decision field's "+
			"job, and a 0 here would be arithmetic standing in for a decision")
}

// The weight/decision coupling is schema-enforced, but EffectiveWeight must fail
// closed if it is ever violated — returning 1 (a grant) for an under-specified
// policy would be the permissive reading of a value nobody classified.
func TestAnUnderSpecifiedPolicyFailsClosed(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	a := at(now.Add(-time.Hour), now.Add(time.Hour))

	// decision=weight with no weight: impossible in the schema, and zero here.
	broken := policy(DecisionWeight, nil)
	assert.Zero(t, a.EffectiveWeight(now, broken),
		"a weight decision with no weight must fail CLOSED (zero), not open (1): "+
			"an under-specified policy cannot be read as full trust")

	// An unrecognised decision string.
	unknown := policy(Decision("maybe"), f64(0.5))
	assert.Zero(t, a.EffectiveWeight(now, unknown),
		"an unrecognised decision must fail closed, not fall through to accept")

	_, err := a.LiveFor(now, unknown)
	require.Error(t, err, "and it must not report the attestation as live")
}

// Permitted is an ALLOW-LIST. This test failed the first time it ran, because
// LiveFor tested `!= reject`, which reads identically for the three named
// decisions and diverges for the fourth -- an unrecognised one. That fourth case
// arrives by accident (a policy row written by a newer version of this software,
// or by a psql session) and it is the only case where the permissive reading
// hands out trust.
func TestOnlyAcceptAndWeightPermitAnAttestation(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	a := at(now.Add(-time.Hour), now.Add(time.Hour))

	cases := []struct {
		decision Decision
		weight   *float64
		permit   bool
	}{
		{DecisionAccept, nil, true},
		{DecisionWeight, f64(0.5), true},
		{DecisionReject, nil, false},
		// Unclassified values, all refused:
		{Decision(""), nil, false},
		{Decision("maybe"), f64(0.5), false},
		{Decision("ACCEPT"), nil, false},
		{Decision("accept "), nil, false},
	}
	for _, tc := range cases {
		t.Run(string(tc.decision), func(t *testing.T) {
			p := policy(tc.decision, tc.weight)
			ok, err := a.LiveFor(now, p)
			if tc.permit {
				require.NoError(t, err)
				assert.True(t, ok)
			} else {
				require.Error(t, err,
					"decision %q must not permit an attestation", tc.decision)
				assert.False(t, ok)
				assert.Zero(t, a.EffectiveWeight(now, p))
			}
		})
	}
}

// Liveness is checked BEFORE policy, so a caller cannot learn a receiver's stance
// toward an attestor from the handling of an attestation that is not even live.
// That leak is small but real: "you reject them anyway" is information about the
// receiver's policy graph.
func TestLivenessIsCheckedBeforePolicySoPolicyIsNotLeaked(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	expired := at(now.Add(-48*time.Hour), now.Add(-time.Hour))

	// With a REJECTING policy, an expired attestation must report the expiry, not
	// the rejection — otherwise the error distinguishes "expired" from "expired
	// and also rejected", which is a policy disclosure.
	_, err := expired.LiveFor(now, policy(DecisionReject, nil))
	require.ErrorIs(t, err, ErrAttestationNotHonoured)

	// With no policy at all, an expired attestation must ALSO report expiry rather
	// than ErrNoPolicy. Same reason: ErrNoPolicy would confirm the receiver has no
	// policy row for that attestor, which is a fact about the receiver.
	err2 := func() error {
		_, err := expired.LiveFor(now, nil)
		return err
	}()
	require.ErrorIs(t, err2, ErrAttestationNotHonoured)
	require.NotErrorIs(t, err2, ErrNoPolicy,
		"a lapsed attestation must not disclose whether a policy exists")
}

// §7.17.2's claim is a CLAIM. Decoding must refuse anything this build does not
// understand, because a silently dropped key produces a claim that reads as
// authoritative while missing the field that mattered — "we read vanguard=false"
// when the attestor actually sent "vanguardd=true".
func TestDecodeClaimRefusesWhatItDoesNotUnderstand(t *testing.T) {
	t.Run("the spec's own example parses", func(t *testing.T) {
		raw := []byte(`{"level":4,"contribution_score":12340,"vanguard":true}`)
		c, err := DecodeClaim(raw)
		require.NoError(t, err)
		assert.Equal(t, 4, c.Level)
		assert.Equal(t, int64(12340), c.ContributionScore)
		assert.True(t, c.Vanguard)
	})

	t.Run("an unknown key is refused, not ignored", func(t *testing.T) {
		// A misspelled or newer field must not parse as "absent". With
		// DisallowUnknownFields off, this would decode as Claim{Level:0} — a
		// receiver believing a level-0 claim because it misspelled the key.
		raw := []byte(`{"level":4,"vanguardd":true}`)
		_, err := DecodeClaim(raw)
		require.Error(t, err,
			"an unknown field must be an error: a receiver that cannot read the "+
				"claim must not treat the unreadable part as false")
	})

	t.Run("garbage is refused", func(t *testing.T) {
		for _, raw := range []string{`not json`, `[]`, `"a string"`, `{`} {
			_, err := DecodeClaim([]byte(raw))
			require.Error(t, err, "%q must not decode", raw)
		}
	})

	t.Run("a wrong type is refused rather than coerced", func(t *testing.T) {
		raw := []byte(`{"level":"four","contribution_score":1,"vanguard":false}`)
		_, err := DecodeClaim(raw)
		require.Error(t, err,
			"a level sent as a string must not be coerced to 0 -- 0 is a real "+
				"level and a silent coercion would understate a high-trust user")
	})
}

// The claim must round-trip through storage unchanged, which is a property of the
// encode/decode pair rather than of either half. Asserting on the struct alone
// would pass even if the stored JSON carried different keys.
func TestClaimRoundTripsThroughStorage(t *testing.T) {
	original := Claim{Level: 4, ContributionScore: 12340, Vanguard: true}

	raw, err := json.Marshal(original)
	require.NoError(t, err)

	back, err := DecodeClaim(raw)
	require.NoError(t, err)
	assert.Equal(t, original, back)

	// And the stored form is an OBJECT, which is what migration 98's
	// reputation_attestations_claim_is_object CHECK requires.
	var probe any
	require.NoError(t, json.Unmarshal(raw, &probe))
	assert.IsType(t, map[string]any{}, probe,
		"the claim must store as a JSON object: a bare scalar would be a claim "+
			"about an unnamed thing")
}
