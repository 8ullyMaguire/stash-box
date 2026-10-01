// Onion-routed metadata sync: the wire. Phase 4 Step 7 (SPEC §7.17.4).
//
//	"Metadata snapshots sync between peers over onion routing (Tor, I2P, or a
//	 mesh-specific onion protocol) so peers do not learn each other's addresses.
//	 What crosses the wire is ONLY: signed metadata records, snapshot collage
//	 hashes, reputation attestations, and peer capability/taste profiles. FULL
//	 CONTENT NEVER TRAVERSES THIS PATH -- it uses the content plane."
//
// This file follows the discipline already established in wire.go for the
// identification plane: a CLOSED set of field kinds, checked by reflection, so
// "full content never traverses this path" is a property of the types rather
// than a promise in a comment. A comment can be wrong; a test that fails by name
// on a new field type cannot be ignored quietly.
//
// The hash/bytes distinction is the subtle part and is pinned by its own test:
// a FULL content hash crosses this path (peers need it to prove a replica
// matches) and a content PATH never does.

package federation

import (
	"fmt"
	"sort"
	"strings"
	"time"

	// The SAME uuid package wire.go and ask.go use, deliberately. The sync payload
	// lives beside them and is compared against their types -- a Question's QueryID
	// and a MetadataRecord's RecordID are both ids on the same boundary, and mixing
	// two uuid packages in one package means every cross-boundary comparison needs a
	// conversion, each of which is a place for the wrong id to be used.
	"github.com/google/uuid"
)

// SyncPayload is one metadata snapshot offered to a peer.
//
// Named SyncPayload rather than Snapshot because the snapshot is the DATA and the
// payload is the envelope: the envelope carries what the receiver needs to decide
// whether to accept it (a version, a signature, a hash) and nothing else. §7.17.4
// enumerates exactly four kinds of thing crossing this path, and each of them has
// one field here.
type SyncPayload struct {
	// PayloadVersion is the envelope version, so a peer can refuse a payload it
	// does not understand instead of half-parsing it. §7.17.4 does not specify a
	// wire format, so this instance chooses one and refuses the unknown -- which is
	// the interoperability rule that makes choosing safe.
	PayloadVersion int

	// SnapshotID is the sender's id for this snapshot. The SENDER's id: a peer must
	// never key its storage off a value it received without having one of its own,
	// which is the same rule Question.QueryID follows and for the same reason.
	SnapshotID uuid.UUID

	// FromInstanceID is who sent it, in the federation identity from migration 96.
	// A claim, not an authenticated fact -- §7.17.3's signature is what
	// authenticates it, and a payload whose FromInstanceID disagrees with the
	// signature is refused rather than reconciled.
	FromInstanceID uuid.UUID

	// Records are the signed metadata records: the first of §7.17.4's four kinds.
	//
	// Signed METADATA, so a record carries the identity that signed it and the
	// signature itself. The signature crosses the wire because the receiver has to
	// verify it against the sender's published key, and §7.17.4's "signed metadata
	// records" is a requirement about verifiability rather than a description.
	Records []MetadataRecord

	// CollageHashes are the snapshot collage hashes: the second kind. HASHES, and
	// the plural is the whole point -- a hash is a fixed-size digest, so it
	// identifies content without carrying it. This is the field a "just send the
	// image" change would attack, so it is a []HashValue rather than a string:
	// a digest has one representation and a path has many.
	CollageHashes []CollageHash

	// Attestations are the reputation attestations: the third kind.
	//
	// §7.17.2's rule travels with them: an attestation is a CLAIM ("instance A
	// believes user U is level 4"), never a copy. The claim and the rows needed to
	// re-derive it both cross, because §7.17.2 requires the receiver to recompute
	// rather than adopt -- "a peer that stores the level without the events has
	// adopted a second source of truth it cannot audit".
	Attestations []AttestationClaim

	// Profiles are the peer capability/taste profiles: the fourth and last kind.
	Profiles []PeerProfile
}

// MetadataRecord is one signed metadata record (§7.17.4's first kind).
type MetadataRecord struct {
	// RecordID is the sender's id for this record.
	RecordID uuid.UUID

	// EntityType names the kind of thing ("scene", "performer", "studio"), from a
	// closed set on the receiving side.
	EntityType string

	// EntityID is the SENDER's id for the entity. Resolved locally or not at all: a
	// peer inventing an id that happens to match a local row is the confusion the
	// identification plane's F2 rule exists to prevent, and it applies here too.
	EntityID uuid.UUID

	// Signature is the sender's signature over the record's contents, hex-encoded.
	//
	// A hex STRING and not []byte, and that is a real narrowing: a byte slice here
	// would be indistinguishable from the blob F1 exists to keep out of a payload,
	// so the reflection guard could not allow the signature without allowing
	// content. Hex is text, hex is verifiable, and text can be pattern-checked.
	Signature string

	// SigningKeyID is which of the sender's keys signed it, so a receiver holding
	// several can pick the right one and so a rotated key does not invalidate the
	// whole snapshot.
	SigningKeyID uuid.UUID

	// RecordedAt is when the sender recorded it, so a receiver can order records
	// without trusting arrival order.
	RecordedAt time.Time
}

// CollageHash is a snapshot collage hash (§7.17.4's second kind).
//
// A NAMED type over a fixed-size digest, and the named type is the guard. There is
// no field anywhere in this payload where a caller can write a filesystem path, a
// URL, or an object key and have it be a legal value of the right shape: the only
// thing a CollageHash can hold is a hex digest of a stated length.
type CollageHash struct {
	// EntityID is the sender's id for the entity this collage belongs to.
	EntityID uuid.UUID

	// Digest is the hex-encoded content hash. Hex, not raw bytes, for the same
	// reason Signature is: a []byte field in this payload would be the blob the
	// closed-set guard is there to refuse.
	Digest string

	// Algorithm names the digest function, because "a hash" is not one thing and a
	// receiver cannot verify a digest whose algorithm it does not know. §7.17.4
	// says "collage hashes" without naming an algorithm, so the algorithm travels
	// with the value.
	Algorithm string
}

// AttestationClaim is one reputation attestation crossing the wire (§7.17.4's
// third kind).
//
// §7.17.2's distinction is carried structurally: ClaimedLevel is a claim about
// what the ATTESTING instance believes, and SupportingEventIDs are the events it
// based that on. A receiver that stored ClaimedLevel without the events would be
// adopting a trust model it cannot audit, which §7.17.2 names as the whole safety
// property of the mechanism.
type AttestationClaim struct {
	AttestationID uuid.UUID

	// AttestorInstanceID is who is making the claim. Not the user: the claim is
	// "instance A believes...", and the receiver weights it by its trust in A
	// (§7.17.2: weighting is per-receiver policy and never automatic).
	AttestorInstanceID uuid.UUID

	// SubjectUserID is who the claim is about.
	SubjectUserID uuid.UUID

	// ClaimedLevel is the level being claimed. A CLAIM: the field is named for
	// that, and the same word appears in the comment on the struct, because a
	// receiver that promotes this to a local truth has adopted someone else's
	// thresholds (the privilege-escalation vector §7.17.2 names).
	ClaimedLevel int

	// SupportingEventIDs are the events the attestor based the claim on. They cross
	// so the receiver can recompute rather than adopt.
	SupportingEventIDs []uuid.UUID

	// DecaysAt is when the claim needs re-signing. §7.17.2: "attestation weight
	// decays and requires re-signing, so a lapsed contributor's standing does not
	// persist indefinitely" -- so the receiver needs to know when this one goes
	// stale, and cannot guess.
	DecaysAt time.Time
}

// PeerProfile is one peer's capability and taste profile (§7.17.4's fourth kind).
//
// §7.17.3 makes these the basis of peering ("Instances peer on taste-vector
// similarity ... capability compatibility, and mutual attestation"), so what
// crosses is the profile a comparison needs -- not the taste vector itself. The
// digest is what a cosine comparison is computed over, and shipping the vector
// would let a peer reconstruct a taste profile the owner never agreed to publish.
type PeerProfile struct {
	InstanceID uuid.UUID

	// CapabilityTags are the capabilities this instance has, for §7.17.3's
	// "capability compatibility". Names, not versions of internal APIs.
	CapabilityTags []string

	// TasteVectorDigest is the digest of this instance's taste vector, not the
	// vector. §7.17.3 peers on taste-vector SIMILARITY, and a digest cannot be
	// compared for similarity -- so what crosses is the vector's identity, and the
	// similarity is computed by the instance that owns the vector, or by exchanging
	// vectors under a policy this payload does not implement yet.
	//
	// Shipping the vector instead would let every peer reconstruct an owner's taste
	// profile, which is the profile §7.18.5's anonymous level exists to withhold.
	// So the field is a digest, and a receiver that needs similarity gets it from
	// the owner's own comparison rather than by reading the vector here.
	TasteVectorDigest string

	// ReportedAt is when the profile was generated, so a stale profile is visible
	// rather than silently current.
	ReportedAt time.Time
}

// SyncPayloadVersion is the envelope version this build speaks.
//
// A single constant, and refusing anything else, rather than tolerating unknown
// fields. §7.17.4 does not specify a format, so the interop rule has to be
// explicit: two versions that do not understand each other refuse, loudly, rather
// than one silently dropping fields the other expected.
const SyncPayloadVersion = 1

// MaxRecordsPerPayload bounds one payload.
//
// A bound, because an unbounded []MetadataRecord is a denial-of-service surface
// aimed at the receiver: §7.17.4 makes the mesh peer-to-peer, so the peer sending
// is not the operator running the instance. The limit is enforced on the way IN,
// because by the time a payload is large enough to matter, accepting it is already
// the damage.
const MaxRecordsPerPayload = 5000

// MaxProfilesPerPayload bounds the profile list for the same reason.
const MaxProfilesPerPayload = 64

// KnownCapabilityTags is the CLOSED set of capabilities a peer may advertise,
// named for §7.17.3's peering table.
//
// The tags are the tier table's rows: a full peer carries metadata, snapshots,
// content, quests and ranked discovery. Which tag a peer sends is what the receiver
// compares for "capability compatibility", so the vocabulary has to be shared
// vocabulary -- and a closed set is how it stays shared.
//
// A map rather than a slice because this is a membership test on a payload the
// receiver did not write.
var KnownCapabilityTags = map[string]bool{
	"metadata":         true,
	"snapshots":        true,
	"content":          true,
	"quests":           true,
	"ranked-discovery": true,
}

func knownCapabilityTags() []string {
	out := make([]string, 0, len(KnownCapabilityTags))
	for t := range KnownCapabilityTags {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

// Validate checks a payload this instance is about to ACCEPT.
//
// Receiver-side and fail-closed, which is the direction that matters: every rule
// here is something a peer could get wrong or could get wrong on purpose, and the
// receiver is the side that pays.
func (p *SyncPayload) Validate() error {
	if p.PayloadVersion != SyncPayloadVersion {
		return fmt.Errorf("payload is version %d and this instance speaks %d: refusing "+
			"rather than half-parsing a snapshot whose fields may not mean what this "+
			"build assumes", p.PayloadVersion, SyncPayloadVersion)
	}

	if p.SnapshotID == uuid.Nil {
		return fmt.Errorf("a payload needs the sender's snapshot id")
	}
	if p.FromInstanceID == uuid.Nil {
		// Not "needs a from": the receiver has to be able to name who it is talking
		// to before it can decide whether to trust the claim inside. §7.17.2's
		// "weighting is per-receiver policy" needs an identity to weigh against.
		return fmt.Errorf("a payload needs the sending instance's id")
	}

	if len(p.Records) > MaxRecordsPerPayload {
		return fmt.Errorf("payload carries %d records and the maximum is %d", len(p.Records),
			MaxRecordsPerPayload)
	}
	if len(p.Profiles) > MaxProfilesPerPayload {
		return fmt.Errorf("payload carries %d profiles and the maximum is %d",
			len(p.Profiles), MaxProfilesPerPayload)
	}

	for _, r := range p.Records {
		if r.RecordID == uuid.Nil {
			return fmt.Errorf("a record needs the sender's record id")
		}
		if r.EntityID == uuid.Nil {
			return fmt.Errorf("a record needs the sender's entity id")
		}
		if strings.TrimSpace(r.EntityType) == "" {
			return fmt.Errorf("a record needs an entity type")
		}
		if strings.TrimSpace(r.Signature) == "" {
			// An unsigned record is not a signed metadata record, which is the only
			// kind §7.17.4 says crosses this path. Requiring the signature is what
			// makes that sentence true rather than aspirational.
			return fmt.Errorf("a record carries no signature, and 7.17.4 says what " +
				"crosses this path is SIGNED metadata records")
		}
		if r.SigningKeyID == uuid.Nil {
			return fmt.Errorf("a record names no signing key, so a receiver holding " +
				"several of the sender's keys cannot tell which one signed it")
		}
		// Same check the identification plane applies to a question's free text: a
		// signature is hex, and a hex string with a scheme or a path separator in it
		// is not a signature.
		if IsSuspiciousValue(r.Signature) {
			return fmt.Errorf("a record's signature contains what looks like a path, " +
				"URL or internal address; 7.17.4 carries signed metadata, not references " +
				"to where anything lives")
		}
		if IsSuspiciousValue(r.EntityType) {
			return fmt.Errorf("a record's entity type contains what looks like a path, " +
				"URL or internal address")
		}
	}

	for _, h := range p.CollageHashes {
		if h.EntityID == uuid.Nil {
			return fmt.Errorf("a collage hash needs the sender's entity id")
		}
		if err := validateDigest(h.Digest, h.Algorithm); err != nil {
			return err
		}
	}

	for _, a := range p.Attestations {
		if a.AttestationID == uuid.Nil {
			return fmt.Errorf("an attestation needs an id")
		}
		if a.AttestorInstanceID == uuid.Nil {
			return fmt.Errorf("an attestation needs the ATTESTING instance's id: the " +
				"claim is 'instance A believes...', and a receiver weights it by its " +
				"trust in A (7.17.2)")
		}
		if a.SubjectUserID == uuid.Nil {
			return fmt.Errorf("an attestation needs the subject user it is about")
		}
		// §7.17.2: "an attestation is a CLAIM, never a copy". A claim with no
		// supporting events is a level with no way to re-derive it, and the receiver
		// would be adopting a second source of truth it cannot audit -- which §7.17.2
		// calls the whole safety property of the mechanism.
		if len(a.SupportingEventIDs) == 0 {
			return fmt.Errorf("an attestation cites no supporting events, so the " +
				"claimed level could not be re-derived: 7.17.2 requires the events " +
				"to travel with the claim, and a peer storing the level without them " +
				"has adopted a source of truth it cannot audit")
		}
		if a.DecaysAt.IsZero() {
			return fmt.Errorf("an attestation has no decay moment, and 7.17.2 requires " +
				"re-signing so a lapsed contributor's standing does not persist " +
				"indefinitely")
		}
	}

	for _, pr := range p.Profiles {
		if pr.InstanceID == uuid.Nil {
			return fmt.Errorf("a peer profile needs an instance id")
		}
		for _, tag := range pr.CapabilityTags {
			// A capability tag is checked by MEMBERSHIP in this instance's closed
			// set, not by IsSuspiciousValue's pattern.
			//
			// Measured, and this was a real false positive: internalHostnames contains
			// a bare "metadata" alongside the GCP metadata-service hostnames, so
			//
			//	IsSuspiciousValue("metadata")  == true
			//	IsSuspiciousValue("search")    == false
			//
			// and §7.17.3's capability vocabulary is full of ordinary English. A peer
			// advertising the most obvious capability in this specification was
			// refused.
			//
			// IsSuspiciousValue is NOT weakened, because it guards free-text user
			// descriptions elsewhere in this package where substring matching is worth
			// the false positives. Here the vocabulary is OURS: §7.17.3 names the
			// capabilities, so an unknown tag is not a new capability to consider but
			// a peer inventing one, and a closed set refuses that by construction
			// rather than by pattern luck.
			//
			// The membership check is STRICTER than the pattern in the direction that
			// matters: it also refuses a tag that is merely well-formed but unknown,
			// which the pattern would have allowed.
			if !KnownCapabilityTags[tag] {
				return fmt.Errorf("capability %q is not one this instance recognises "+
					"(%s): refusing rather than recording a capability this build has "+
					"no behaviour for", tag, strings.Join(knownCapabilityTags(), ", "))
			}
		}
		// The taste digest is validated as a SHA-256 by FIXED ALGORITHM, not by a
		// name from the payload.
		//
		// PeerProfile has no Algorithm field (unlike CollageHash), so the earlier
		// version of this check passed the literal string "taste-vector" as the
		// algorithm -- which is not an algorithm at all, and validateDigest
		// correctly refused it. Two options, and the second is right:
		//
		//   (a) add an Algorithm field to PeerProfile, letting a peer choose;
		//   (b) fix the algorithm for this one field.
		//
		// (b), because §7.17.3 peers on taste-vector similarity and this instance
		// decides how its own taste vector is summarised. A field a peer can set
		// would mean a peer could announce a taste digest under an algorithm this
		// build cannot verify, and the profile would be stored as though it had
		// been checked. So the algorithm is ours, named here, and the peer supplies
		// only the digest.
		if err := validateDigest(pr.TasteVectorDigest, tasteVectorDigestAlgorithm); err != nil {
			return err
		}
		for _, tag := range pr.CapabilityTags {
			if strings.TrimSpace(tag) == "" {
				return fmt.Errorf("a peer profile carries an empty capability tag")
			}
			// The path/URL check on tags is gone, replaced by the membership check
			// above: no unknown tag reaches this point, so every tag that does is one
			// of ours, and ours contain no separators by construction. Keeping both
			// would keep the "metadata" false positive.
		}
	}

	return nil
}

// tasteVectorDigestAlgorithm is the algorithm this build summarises a taste vector
// with, for PeerProfile.TasteVectorDigest.
//
// A constant rather than a per-payload field, because this instance owns the taste
// vector being summarised and a peer has no business choosing how it is hashed.
const tasteVectorDigestAlgorithm = "sha256"

// Digest algorithms this build accepts, and their hex lengths.
//
// A closed set with the length stated per algorithm, rather than "any hex string".
// "Any hex" would accept a 4-character digest that cannot identify anything, and a
// receiver comparing it against a full hash would find no match and conclude the
// content differs -- which is the failure a peer could induce deliberately.
var digestHexLengths = map[string]int{
	"sha256": 64,
	"sha512": 128,
	// BLAKE3 is 32 bytes -> 64 hex chars, same length as SHA-256 but a different
	// algorithm, which is exactly why the algorithm name travels with the digest
	// (CollageHash) or is fixed by this build (PeerProfile).
	"blake3": 64,
}

// validateDigest checks that a digest is the hex encoding the named algorithm
// produces.
//
// Returns an error naming the algorithm, because a mismatch here is either a bug or
// an attempt to make the receiver compare a digest it will never match.
func validateDigest(digest, algorithm string) error {
	if strings.TrimSpace(algorithm) == "" {
		return fmt.Errorf("a digest names no algorithm, and a receiver cannot verify " +
			"a digest whose algorithm it does not know")
	}
	want, ok := digestHexLengths[strings.ToLower(algorithm)]
	if !ok {
		return fmt.Errorf("digest algorithm %q is not one this instance accepts (%s): "+
			"refusing rather than storing a digest that will never be verifiable",
			algorithm, strings.Join(knownDigestAlgorithms(), ", "))
	}
	if len(digest) != want {
		return fmt.Errorf("digest is %d hex characters and %s produces %d: a digest of "+
			"the wrong length compares unequal against every real hash, so accepting "+
			"it would let a peer make the receiver conclude content differs when it "+
			"matches", len(digest), algorithm, want)
	}
	for i := 0; i < len(digest); i++ {
		c := digest[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return fmt.Errorf("digest contains %q, which is not a hex character", string(c))
		}
	}
	return nil
}

func knownDigestAlgorithms() []string {
	out := make([]string, 0, len(digestHexLengths))
	for a := range digestHexLengths {
		out = append(out, a)
	}
	return out
}
