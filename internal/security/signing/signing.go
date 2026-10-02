// Package signing provides the canonical bytes and Ed25519 verification for a published taste
// profile.
//
// WHY THIS EXISTS. §7.25.7 makes two claims about a published profile: it is "signed and computed,
// not self-described -- an instance cannot claim a taste its data does not show". Without
// verification the signature is decoration: a column carrying a string nobody checks is not a
// guarantee, it is a field. So the signature has to be over bytes BOTH SIDES derive
// independently, or it proves only that one side is self-consistent.
//
// THE CANONICAL FORM IS THE WHOLE DESIGN, and it is easy to get wrong in three ways:
//
//  1. WHAT IS COVERED. vector, provenance, sample_size and computed_at. NOT published_at (the
//     moment of publication is not a claim about taste) and NOT signature itself. A signature that
//     covered its own field would be circular.
//
//  2. DETERMINISM. Map iteration is randomised in Go, so encoding a map by ranging over it produces
//     different bytes for the same profile and a correct signature fails verification roughly always.
//     Every map is emitted with its KEYS SORTED, and every float through strconv, which is
//     shortest-round-trip and therefore stable.
//
//  3. CANONICAL NUMBERS. computed_at is formatted in UTC at SECOND precision. Two encoders in
//     different time zones must produce identical bytes, and a timestamp that reaches the database
//     with a zone attached will not survive a round trip otherwise.
//
// WHY Ed25519. It is in the standard library, so there is no dependency to audit and no key-format
// negotiation to get wrong; verification is a pure function of (message, signature, public key), so
// a verifier needs no secret and no state. §7.17.2 requires keys to ROTATE and to be an ARRAY for
// that reason, which is why Verify takes a SET of keys and tries each: a signature made before a
// rotation must still verify against the key that signed it.
package signing

import (
	"crypto/ed25519"
	"crypto/sha512"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Errors returned by Verify. Distinguishable on purpose: "no key matched" and "this profile is not
// signed" are different answers to a caller, and collapsing them would make a rotated key
// indistinguishable from a forgery.
var (
	// ErrUnsigned means the profile carries no signature at all. §7.25.7 requires a signature, so
	// this is a refusal rather than a soft pass.
	ErrUnsigned = errors.New("signing: profile is unsigned")

	// ErrNoMatchingKey means the profile IS signed but none of the verifier's keys validated it.
	// Distinct from ErrUnsigned so a rotation does not read as a forgery.
	ErrNoMatchingKey = errors.New("signing: no supplied key validates this signature")

	// ErrMalformedKey means a key was supplied that could not be decoded, so it could not be
	// tried. Reported separately because it is an operator problem, not an attack.
	ErrMalformedKey = errors.New("signing: key is not valid base64 Ed25519")
)

// Key is a public key in the form instances publish: base64 of the 32 raw bytes, no PEM armour.
//
// base64 rather than PEM because the column is JSONB holding an array of keys and these travel
// inside federation documents; a PEM block's headers and line breaks are noise there, and parsing
// them is a second format to get wrong.
type Key struct {
	// Value is the base64-encoded 32-byte Ed25519 public key.
	Value string
	// Label names the key for diagnostics only ("current", "2026-01"). Never used in verification
	// and never trusted: a label is chosen by whoever published the key.
	Label string
}

// NewKey builds a Key from raw 32 public-key bytes.
func NewKey(pub ed25519.PublicKey, label string) Key {
	return Key{Value: base64.StdEncoding.EncodeToString(pub), Label: label}
}

// Profile is the CLAIM a signature covers. It is deliberately the four fields §7.25.7 says a
// profile asserts about itself, and deliberately NOT the whole row.
type Profile struct {
	// Vector maps a taste key to a weight in [0,1]. Sparse.
	Vector map[string]float64
	// Provenance maps a taste key to the number of votes behind it.
	Provenance map[string]int
	// SampleSize is the population the vector was computed from.
	SampleSize int
	// ComputedAt is when the vector was computed. Second precision, UTC.
	ComputedAt time.Time
}

// CanonicalBytes renders the exact bytes a signature is over.
//
// Exported because the ENCODER needs it too, and because a test that pins the format is the only
// thing that stops the two sides drifting apart: if this function changes, previously published
// signatures stop verifying, which is a breaking change to a public artifact and should be a
// deliberate one. The version prefix exists for exactly that: a future format is CanonicalBytesV2
// rather than a silent redefinition of this one.
func CanonicalBytes(p Profile) []byte {
	var b strings.Builder

	b.WriteString("stash-box/taste-profile/v1\n")

	// Counts first, so a reader can tell a truncated payload from a reordered one.
	fmt.Fprintf(&b, "sample_size=%d\n", p.SampleSize)
	b.WriteString("computed_at=" + p.ComputedAt.UTC().Truncate(time.Second).Format(time.RFC3339) + "\n")

	b.WriteString("vector=")
	writeWeights(&b, p.Vector)

	b.WriteString("provenance=")
	writeCounts(&b, p.Provenance)

	return []byte(b.String())
}

// writeWeights emits `k:v` pairs with the keys SORTED.
//
// Sorted, because Go randomises map iteration: ranging over the same map twice can emit the pairs
// in a different order, and a signature over bytes that reorder themselves verifies only by
// accident. This is the single most likely way to get this package wrong.
func writeWeights(b *strings.Builder, m map[string]float64) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(k)
		b.WriteByte('=')
		// 'g' with -1 precision is shortest round-trip, so 0.5 renders as "0.5" rather than
		// "0.50000000000000000" on one side and something else on the other.
		b.WriteString(strconv.FormatFloat(m[k], 'g', -1, 64))
	}
	b.WriteByte('\n')
}

// writeCounts emits provenance the same way. Separate from writeWeights because the value types
// differ (int, not float64) and a shared helper would need an `any` and lose the type safety that
// keeps a float from being formatted as an int.
func writeCounts(b *strings.Builder, m map[string]int) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for i, k := range keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(strconv.Itoa(m[k]))
	}
	b.WriteByte('\n')
}

// Sign produces a base64 signature over the profile's canonical bytes.
//
// The private key's length is checked rather than assumed: a wrong-length key makes
// ed25519.Sign PANIC, and a panic in a publish path is a denial of service for the operator
// pressing the button.
func Sign(priv ed25519.PrivateKey, p Profile) (string, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return "", fmt.Errorf("signing: private key is %d bytes, want %d",
			len(priv), ed25519.PrivateKeySize)
	}
	sig := ed25519.Sign(priv, CanonicalBytes(p))
	return base64.StdEncoding.EncodeToString(sig), nil
}

// Verify checks a base64 signature against the profile and a SET of keys.
//
// The set, rather than one key, is §7.17.2's requirement that keys rotate: a signature made before
// a rotation must still verify against the key that signed it, and a verifier holding only the
// newest key would declare every old profile forged.
//
// Returns nil when ANY key validates. Every key is tried even after one succeeds, so that a
// malformed key later in the list is still reported -- a verifier that returned early would hide
// its own misconfiguration behind a success.
func Verify(signature string, p Profile, keys []Key) error {
	if strings.TrimSpace(signature) == "" {
		return ErrUnsigned
	}

	sig, err := base64.StdEncoding.DecodeString(signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		// A signature of the wrong LENGTH is not a key problem, it is a malformed signature, and
		// it is reported as "no key matched" because no key can match it.
		return fmt.Errorf("%w: signature is %d bytes after base64 decode", ErrNoMatchingKey, len(sig))
	}

	msg := CanonicalBytes(p)

	var malformed []string
	matched := false
	for _, k := range keys {
		pub, err := base64.StdEncoding.DecodeString(k.Value)
		if err != nil || len(pub) != ed25519.PublicKeySize {
			malformed = append(malformed, k.Label)
			continue
		}
		if ed25519.Verify(ed25519.PublicKey(pub), msg, sig) {
			matched = true
		}
	}

	if len(malformed) > 0 {
		// Reported even on success: a key this verifier cannot read is a key it will never
		// validate with, and that is worth knowing before the rotation it belongs to matters.
		return fmt.Errorf("%w (also unparseable: %s)", ErrMalformedKey, strings.Join(malformed, ", "))
	}
	if !matched {
		return ErrNoMatchingKey
	}
	return nil
}

// Digest returns a short stable identifier for a profile's canonical bytes.
//
// Not a security primitive and not a signature: it exists so two sides can compare claims cheaply
// and so a log line can name a profile without printing its vector. sha512 truncated to 16 bytes
// because collision resistance is not what this is for, and a full digest in a URL is noise.
func Digest(p Profile) string {
	sum := sha512.Sum512_256(CanonicalBytes(p))
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}
