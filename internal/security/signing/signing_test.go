package signing

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testProfile() Profile {
	return Profile{
		Vector:     map[string]float64{"tag:hdr": 0.5, "performer:abc": 0.25, "studio:x": 1.0},
		Provenance: map[string]int{"tag:hdr": 40, "performer:abc": 3},
		SampleSize: 400,
		ComputedAt: time.Date(2026, 10, 2, 12, 0, 0, 0, time.UTC),
	}
}

// The property the whole package exists for: a signature verifies against the profile it covers,
// and fails against any change to what that profile claims.
func TestSignAndVerifyRoundTrip(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)

	p := testProfile()
	sig, err := Sign(priv, p)
	require.NoError(t, err)

	require.NoError(t, Verify(sig, p, []Key{NewKey(pub, "current")}),
		"a signature this package produced must verify")
}

// THE DETERMINISM TEST, and it is the one that matters most here.
//
// Go randomises map iteration, so ranging over the same map twice can emit pairs in a different
// order. If CanonicalBytes did that, a correct signature would fail verification most of the time
// and pass by luck -- the worst failure mode, because it looks intermittent rather than broken.
func TestCanonicalBytesAreIdenticalAcrossRepeatedCalls(t *testing.T) {
	p := testProfile()

	first := string(CanonicalBytes(p))
	for range 200 {
		require.Equal(t, first, string(CanonicalBytes(p)),
			"canonical bytes must be a pure function of the profile; randomised map iteration "+
				"would make a correct signature fail verification intermittently")
	}
}

// The same, with enough keys that a reordering is near-certain if one is possible.
func TestCanonicalBytesAreStableWithManyKeys(t *testing.T) {
	vector := make(map[string]float64, 64)
	prov := make(map[string]int, 64)
	for i := range 64 {
		k := "tag:" + strings.Repeat("a", i%8) + string(rune('a'+i%26)) + string(rune('a'+i/26))
		vector[k] = float64(i) / 64
		prov[k] = i
	}
	p := Profile{Vector: vector, Provenance: prov, SampleSize: 64,
		ComputedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}

	first := string(CanonicalBytes(p))
	for range 200 {
		require.Equal(t, first, string(CanonicalBytes(p)))
	}
}

// The canonical form is a PUBLIC ARTIFACT. Changing it invalidates every signature already
// published, so the bytes are pinned here and a change must be deliberate.
func TestTheCanonicalFormatIsPinned(t *testing.T) {
	got := string(CanonicalBytes(Profile{
		Vector:     map[string]float64{"tag:b": 2, "tag:a": 1},
		Provenance: map[string]int{"tag:b": 20, "tag:a": 10},
		SampleSize: 7,
		ComputedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
	}))

	want := "stash-box/taste-profile/v1\n" +
		"sample_size=7\n" +
		"computed_at=2026-01-02T03:04:05Z\n" +
		"vector=tag:a=1,tag:b=2\n" +
		"provenance=tag:a=10,tag:b=20\n"

	assert.Equal(t, want, got,
		"the canonical encoding is a compatibility surface: a published signature is only "+
			"verifiable by someone reproducing these exact bytes")
}

// A profile that CLAIMS something different must not verify under the original signature. This is
// §7.25.7's "an instance cannot claim a taste its data does not show", stated as a test.
func TestAnyChangeToTheClaimBreaksTheSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	keys := []Key{NewKey(pub, "current")}

	original := testProfile()
	sig, err := Sign(priv, original)
	require.NoError(t, err)

	mutations := map[string]func(p Profile) Profile{
		"a weight is raised":       func(p Profile) Profile { p.Vector["tag:hdr"] = 0.9; return p },
		"a weight is added":        func(p Profile) Profile { p.Vector["tag:new"] = 0.1; return p },
		"a weight is removed":      func(p Profile) Profile { delete(p.Vector, "tag:hdr"); return p },
		"the sample size inflates": func(p Profile) Profile { p.SampleSize = 40000; return p },
		"provenance is inflated":   func(p Profile) Profile { p.Provenance["tag:hdr"] = 40000; return p },
		"computed_at moves":        func(p Profile) Profile { p.ComputedAt = p.ComputedAt.Add(time.Hour); return p },
	}

	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			// A copy, so one mutation cannot leak into the next through the shared maps.
			mutated := Profile{
				Vector:     cloneWeights(original.Vector),
				Provenance: cloneCounts(original.Provenance),
				SampleSize: original.SampleSize,
				ComputedAt: original.ComputedAt,
			}
			mutated = mutate(mutated)

			err := Verify(sig, mutated, keys)
			require.Error(t, err,
				"a profile claiming something the signature does not cover must not verify -- "+
					"that is the entire guarantee §7.25.7 asks for")
			assert.ErrorIs(t, err, ErrNoMatchingKey)
		})
	}
}

// A key ROTATION must not invalidate an old signature: §7.17.2 makes keys an array precisely so a
// signature can say what signed it. A verifier holding only the newest key would call every
// historical profile forged.
func TestAnOldSignatureVerifiesAgainstARotatedKeySet(t *testing.T) {
	oldPub, oldPriv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	newPub, _, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)

	p := testProfile()
	sig, err := Sign(oldPriv, p)
	require.NoError(t, err)

	// The instance has rotated: both keys are published, newest last.
	rotated := []Key{NewKey(oldPub, "2025-06"), NewKey(newPub, "current")}

	require.NoError(t, Verify(sig, p, rotated),
		"a signature made before a rotation must still verify against the key that signed it")

	// And with ONLY the new key it must fail, which is what makes the array load-bearing.
	err = Verify(sig, p, []Key{NewKey(newPub, "current")})
	require.ErrorIs(t, err, ErrNoMatchingKey)
}

// UNSIGNED is refused rather than treated as "no claim to check".
func TestAnUnsignedProfileIsRefused(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)

	for _, sig := range []string{"", "   ", "\t\n"} {
		err := Verify(sig, testProfile(), []Key{NewKey(pub, "current")})
		require.ErrorIsf(t, err, ErrUnsigned, "signature %q must be refused as unsigned", sig)
	}
}

// A signature from a DIFFERENT key must not verify, and must not be reported as unsigned.
func TestAForeignSignatureDoesNotVerify(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	otherPub, _, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)

	p := testProfile()
	sig, err := Sign(priv, p)
	require.NoError(t, err)

	err = Verify(sig, p, []Key{NewKey(otherPub, "not-mine")})
	require.ErrorIs(t, err, ErrNoMatchingKey)
	assert.NotErrorIs(t, err, ErrUnsigned,
		"a wrong key is a failed verification, not a missing signature")
}

// A MALFORMED key is an operator problem and is reported as one, distinctly from a forgery --
// otherwise a broken verifier config looks exactly like an attack.
func TestAMalformedKeyIsReportedDistinctly(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	p := testProfile()
	sig, err := Sign(priv, p)
	require.NoError(t, err)

	keys := []Key{
		{Value: "not base64!!", Label: "broken"},
		{Value: base64.StdEncoding.EncodeToString([]byte("too short")), Label: "short"},
	}

	// Reported even though a GOOD key is also present and matches: a verifier that returned early
	// on success would never learn that one of its keys is unreadable.
	err = Verify(sig, p, append(keys, NewKey(pub, "current")))
	require.ErrorIs(t, err, ErrMalformedKey,
		"an unreadable key must surface even on an otherwise-successful verification")

	// With only broken keys, it is the malformed-key error rather than a forgery verdict.
	err = Verify(sig, p, keys)
	assert.ErrorIs(t, err, ErrMalformedKey)
}

// A signature of the wrong LENGTH is a malformed signature, not a key problem.
func TestAWrongLengthSignatureIsRefused(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	keys := []Key{NewKey(pub, "current")}

	for _, sig := range []string{
		base64.StdEncoding.EncodeToString([]byte("short")),
		base64.StdEncoding.EncodeToString(make([]byte, ed25519.SignatureSize+1)),
		"!!!not base64!!!",
	} {
		err := Verify(sig, testProfile(), keys)
		require.ErrorIsf(t, err, ErrNoMatchingKey, "signature %q", sig[:min(12, len(sig))])
	}
}

// A wrong-length private key must be an ERROR, not a panic. ed25519.Sign panics on one, and a
// publish path that panics is a denial of service for whoever pressed the button.
func TestAWrongLengthPrivateKeyIsAnErrorNotAPanic(t *testing.T) {
	for _, n := range []int{0, 1, 32, 63} {
		require.NotPanics(t, func() {
			_, err := Sign(make(ed25519.PrivateKey, n), testProfile())
			require.Errorf(t, err, "a %d-byte private key must be refused", n)
		})
	}
}

// A profile with NO keys cannot verify. Refused rather than vacuously accepted.
func TestVerifyingWithNoKeysIsRefused(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	p := testProfile()
	sig, err := Sign(priv, p)
	require.NoError(t, err)

	require.ErrorIs(t, Verify(sig, p, nil), ErrNoMatchingKey)
	require.ErrorIs(t, Verify(sig, p, []Key{}), ErrNoMatchingKey)
	_ = pub
}

// An EMPTY profile is still a profile. Publishing "{}" and nothing else is a legitimate claim --
// an instance with no taste yet -- so it must sign and verify rather than being special-cased.
func TestAnEmptyProfileSignsAndVerifies(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)

	p := Profile{
		Vector:     map[string]float64{},
		Provenance: map[string]int{},
		SampleSize: 0,
		ComputedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	sig, err := Sign(priv, p)
	require.NoError(t, err)
	require.NoError(t, Verify(sig, p, []Key{NewKey(pub, "current")}))

	// A NIL map is the same claim as an empty one, and must encode identically -- otherwise the
	// same profile signs differently depending on how Go happened to build it.
	var nilVec Profile
	nilVec.SampleSize = 0
	nilVec.ComputedAt = p.ComputedAt
	require.Equal(t, string(CanonicalBytes(p)), string(CanonicalBytes(nilVec)),
		"a nil map and an empty map are the same claim and must produce the same bytes")
}

// Sub-second precision is DROPPED, deliberately. A timestamp that reaches the database may come
// back truncated, and a signature over the fuller value would then fail to verify against its own
// profile.
func TestSubSecondPrecisionIsDroppedSoARoundTripStillVerifies(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)

	p := Profile{
		Vector:     map[string]float64{"tag:a": 0.5},
		Provenance: map[string]int{"tag:a": 1},
		SampleSize: 1,
		ComputedAt: time.Date(2026, 1, 1, 0, 0, 0, 123456789, time.UTC),
	}
	sig, err := Sign(priv, p)
	require.NoError(t, err)

	// What a database round trip does to it.
	roundTripped := p
	roundTripped.ComputedAt = p.ComputedAt.Truncate(time.Second)

	require.NoError(t, Verify(sig, roundTripped, []Key{NewKey(pub, "current")}),
		"a profile must verify after its own timestamp has been truncated by storage")
}

// A TIMEZONE must not change the bytes. Two instances in different zones describing the same
// instant are describing the same profile.
func TestATimezoneDoesNotChangeTheCanonicalBytes(t *testing.T) {
	utc := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	east := utc.In(time.FixedZone("east", 5*3600))

	base := Profile{SampleSize: 1, ComputedAt: utc}
	shifted := Profile{SampleSize: 1, ComputedAt: east}

	require.Equal(t, string(CanonicalBytes(base)), string(CanonicalBytes(shifted)),
		"the same instant in two zones is one profile, and must encode identically")
}

// Digest identifies a claim, so a log can name a profile without printing its vector.
func TestDigestIsStableAndDistinguishesClaims(t *testing.T) {
	p := testProfile()
	require.Equal(t, Digest(p), Digest(p))
	require.NotEqual(t, Digest(p), Digest(Profile{
		Vector: p.Vector, Provenance: p.Provenance, SampleSize: p.SampleSize + 1,
		ComputedAt: p.ComputedAt,
	}))
	assert.NotEmpty(t, Digest(p))
}

// The helpers, and the reason they exist: mutating a shared map in one subtest must not leak into
// the next, which would make a mutation test order-dependent and intermittently vacuous.
func cloneWeights(m map[string]float64) map[string]float64 {
	out := make(map[string]float64, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneCounts(m map[string]int) map[string]int {
	out := make(map[string]int, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

var _ = errors.Is
