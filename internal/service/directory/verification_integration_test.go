//go:build integration

package directory_test

// SIGNATURE VERIFICATION reaching the directory listing -- the last of 7.25.7's four refusals.
//
// 7.25.7 says a published profile is "signed and computed, not self-described -- an instance cannot
// claim a taste its data does not show". Without a verdict on the listing that sentence is
// decoration: the signature is a string in a column and nobody checks it.
//
// These seed a real Ed25519 keypair, sign a real profile with signing.Sign, and read it back
// through the same service path a client uses. Nothing is stubbed, because the property IS the
// round trip -- a verifier that reassembles the wrong bytes passes against a mock and fails against
// a real profile.

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"testing"
	"time"

	"github.com/gofrs/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/stashapp/stash-box/internal/database/testutil"
	"github.com/stashapp/stash-box/internal/security/signing"
	"github.com/stashapp/stash-box/internal/service/directory"
)

// The exact profile the service will reassemble from a seeded row.
func claimFor(sample int, at time.Time) signing.Profile {
	return signing.Profile{
		Vector:     map[string]float64{"tag:hdr": 0.5, "performer:x": 0.25},
		Provenance: map[string]int{"tag:hdr": 40, "performer:x": 3},
		SampleSize: sample,
		ComputedAt: at,
	}
}

// seedSignedInstance writes an instance with a published profile and a real signature.
//
// vector/provenance/sample_size are written as literals and the signature computed over exactly
// those, so a mismatch anywhere in the round trip shows up as a FAILED verification rather than
// being papered over by deriving both sides from the same Go value.
func seedSignedInstance(t *testing.T, name string, sample int, mutate func(*signing.Profile)) (uuid.UUID, *bool) {
	t.Helper()
	ctx := context.Background()

	pub, priv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)

	computedAt := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	claim := claimFor(sample, computedAt)
	if mutate != nil {
		mutate(&claim)
	}
	sig, err := signing.Sign(priv, claim)
	require.NoError(t, err)

	id := uuid.Must(uuid.NewV7())
	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO instances (id, fingerprint, name, capability_profile, public_key,
		                       private_key_encrypted, federation_keys)
		 VALUES ($1, $2, $3, '{"language":"en"}'::jsonb, $4, $5, $6::jsonb)`,
		id, "fp-"+id.String(), name, "pk-"+id.String(), "sk-"+id.String(),
		`[{"value":"`+base64.StdEncoding.EncodeToString(pub)+`","label":"current"}]`)
	require.NoError(t, err)

	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO instance_taste_profile
		   (instance_id, vector, provenance, sample_size, computed_at, published_at, signature)
		 VALUES ($1, $2::jsonb, $3::jsonb, $4, $5, $5, $6)`,
		id,
		`{"tag:hdr":0.5,"performer:x":0.25}`,
		`{"tag:hdr":40,"performer:x":3}`,
		sample, computedAt, sig)
	require.NoError(t, err)

	return id, nil
}

func entryNamed(t *testing.T, name string) *directory.Entry {
	t.Helper()
	svc, err := directory.New(dirQ())
	require.NoError(t, err, "the directory service must build from a real querier")

	l, err := svc.List(context.Background(), directory.Filters{}, 100, 0)
	require.NoError(t, err)
	for i := range l.Entries {
		if l.Entries[i].Name == name {
			return &l.Entries[i]
		}
	}
	t.Fatalf("instance %q was not listed", name)
	return nil
}

// THE POSITIVE CASE: a correctly signed profile verifies.
func TestACorrectlySignedProfileVerifiesInTheListing(t *testing.T) {
	seedSignedInstance(t, "Ver-Signed", 400, nil)

	e := entryNamed(t, "Ver-Signed")
	require.True(t, e.HasProfile)
	require.NotNil(t, e.SignatureVerified,
		"a signature over a well-formed row with a published key must produce a verdict")
	assert.True(t, *e.SignatureVerified,
		"the signing package produced this signature, so the service must verify it")
}

// THE CASE THAT MATTERS: a profile whose VECTOR was altered after signing does not verify.
// This is §7.25.7's guarantee stated as a test -- an instance cannot claim a taste its data does
// not show.
func TestAProfileAlteredAfterSigningDoesNotVerify(t *testing.T) {
	// The signature is computed over a vector claiming 0.5 on tag:hdr, but the ROW stores 0.9.
	seedSignedInstance(t, "Ver-Tampered", 400, func(p *signing.Profile) {
		p.Vector["tag:hdr"] = 0.5 // signed value
	})

	ctx := context.Background()
	_, err := testutil.DB().Exec(ctx,
		`UPDATE instance_taste_profile
		    SET vector = '{"tag:hdr":0.9,"performer:x":0.25}'::jsonb
		  WHERE instance_id = (SELECT id FROM instances WHERE name = 'Ver-Tampered')`)
	require.NoError(t, err)

	e := entryNamed(t, "Ver-Tampered")
	require.NotNil(t, e.SignatureVerified, "a tampered profile must produce a verdict, not silence")
	assert.False(t, *e.SignatureVerified,
		"a profile whose claims were changed after signing must not report as verified")
}

// An INFLATED sample size is the same forgery with a different field, and is the one an operator is
// most tempted by: "40 keys from 40,000 votes" reads as a population.
func TestAnInflatedSampleSizeDoesNotVerify(t *testing.T) {
	seedSignedInstance(t, "Ver-Inflated", 400, nil)

	ctx := context.Background()
	_, err := testutil.DB().Exec(ctx,
		`UPDATE instance_taste_profile SET sample_size = 40000
		  WHERE instance_id = (SELECT id FROM instances WHERE name = 'Ver-Inflated')`)
	require.NoError(t, err)

	e := entryNamed(t, "Ver-Inflated")
	require.NotNil(t, e.SignatureVerified)
	assert.False(t, *e.SignatureVerified)
}

// A profile with NO published key is UNKNOWN, not verified and not refuted.
//
// An instance that published before it published a key has not been caught forging anything.
// Reporting false would accuse it; reporting true would launder an unchecked claim, which is the
// exact failure 7.25.7 is about.
func TestAProfileWithNoPublishedKeyIsUnknownNotVerified(t *testing.T) {
	ctx := context.Background()

	// Signed by a key that is deliberately NOT published.
	pub, priv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	_ = pub
	computedAt := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	sig, err := signing.Sign(priv, claimFor(50, computedAt))
	require.NoError(t, err)

	id := uuid.Must(uuid.NewV7())
	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO instances (id, fingerprint, name, capability_profile, public_key,
		                       private_key_encrypted, federation_keys)
		 VALUES ($1, $2, 'Ver-NoKey', '{}'::jsonb, $3, $4, '[]'::jsonb)`,
		id, "fp-"+id.String(), "pk-"+id.String(), "sk-"+id.String())
	require.NoError(t, err)

	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO instance_taste_profile
		   (instance_id, vector, provenance, sample_size, computed_at, published_at, signature)
		 VALUES ($1, '{"tag:hdr":0.5}'::jsonb, '{"tag:hdr":1}'::jsonb, 50, $2, $2, $3)`,
		id, computedAt, sig)
	require.NoError(t, err)

	e := entryNamed(t, "Ver-NoKey")
	require.True(t, e.HasProfile)
	assert.Nil(t, e.SignatureVerified,
		"with no published key nothing was checked, and 'unknown' is the only honest verdict")
}

// A ROTATED key set still verifies an old signature -- §7.17.2 makes keys an array precisely so
// this holds, and a verifier holding only the newest key would call history forged.
func TestARotatedKeySetStillVerifiesAnOlderSignature(t *testing.T) {
	ctx := context.Background()

	oldPub, oldPriv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	newPub, _, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)

	computedAt := time.Date(2026, 10, 1, 9, 0, 0, 0, time.UTC)
	sig, err := signing.Sign(oldPriv, claimFor(70, computedAt))
	require.NoError(t, err)

	id := uuid.Must(uuid.NewV7())
	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO instances (id, fingerprint, name, capability_profile, public_key,
		                       private_key_encrypted, federation_keys)
		 VALUES ($1, $2, 'Ver-Rotated', '{}'::jsonb, $3, $4, $5::jsonb)`,
		id, "fp-"+id.String(), "pk-"+id.String(), "sk-"+id.String(),
		`[{"value":"`+base64.StdEncoding.EncodeToString(oldPub)+`","label":"2025-06"},`+
			`{"value":"`+base64.StdEncoding.EncodeToString(newPub)+`","label":"current"}]`)
	require.NoError(t, err)

	_, err = testutil.DB().Exec(ctx,
		`INSERT INTO instance_taste_profile
		   (instance_id, vector, provenance, sample_size, computed_at, published_at, signature)
		 VALUES ($1, '{"tag:hdr":0.5,"performer:x":0.25}'::jsonb,
		         '{"tag:hdr":40,"performer:x":3}'::jsonb, 70, $2, $2, $3)`,
		id, computedAt, sig)
	require.NoError(t, err)

	e := entryNamed(t, "Ver-Rotated")
	require.NotNil(t, e.SignatureVerified)
	assert.True(t, *e.SignatureVerified,
		"a signature made before a rotation must still verify against the key that signed it")
}
