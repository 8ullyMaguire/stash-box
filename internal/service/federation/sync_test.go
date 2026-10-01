package federation

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Phase 4 Step 7 tests: the metadata sync wire (SPEC §7.17.4).
//
//	"What crosses the wire is ONLY: signed metadata records, snapshot collage
//	 hashes, reputation attestations, and peer capability/taste profiles. FULL
//	 CONTENT NEVER TRAVERSES THIS PATH -- it uses the content plane."

// ---- the F1 reflection guard, extended to the sync plane ----
//
// wire_test.go proves the field kinds of the IDENTIFICATION payload are closed.
// The same proof is needed here and is written as its own closed set, because the
// two payloads carry different things and a shared set would drift toward whichever
// was written first.

var allowedSyncFieldKinds = map[reflect.Kind]string{
	reflect.String: "string",
	reflect.Slice:  "slice",
	reflect.Struct: "struct",
	reflect.Int:    "int",
}

// allowedSyncConcreteTypes are named types allowed regardless of kind.
//
// uuid.UUID is [16]byte, so its kind is Array -- the same shape as the blob the
// guard exists to exclude. Naming the concrete type is the only way to admit the
// identifier and refuse the bytes.
var allowedSyncConcreteTypes = map[reflect.Type]string{
	reflect.TypeOf(uuid.UUID{}): "uuid.UUID",
	reflect.TypeOf(time.Time{}): "time.Time",
}

// allowedSyncSliceElemTypes are the element types a slice field may hold.
//
// []byte is the important exclusion and it is invisible at the KIND level: both
// []string and []byte are Slices. That is the whole reason this list is by concrete
// type -- a byte slice is exactly how content would cross a path that carries names
// and hashes.
var allowedSyncSliceElemTypes = map[reflect.Type]bool{
	reflect.TypeOf(""):                 true,
	reflect.TypeOf(uuid.UUID{}):        true,
	reflect.TypeOf(time.Time{}):        true,
	reflect.TypeOf(MetadataRecord{}):   true,
	reflect.TypeOf(CollageHash{}):      true,
	reflect.TypeOf(AttestationClaim{}): true,
	reflect.TypeOf(PeerProfile{}):      true,
}

// TEST THE SYNC PAYLOAD NEVER CONTAINS CONTENT BYTES -- the named test, and the
// one encoding a DECISION rather than a mechanic.
//
// What it proves: no field of the sync payload can hold a blob of content without
// a further type being added and reviewed. What it does NOT prove: that a string
// field cannot contain "/etc/passwd". That half is validateDigest and Validate's
// IsSuspiciousValue checks, and the two together are the guard -- the reflection
// stops it being a design accident, the value checks stop it being a value.
func TestTheSyncPayloadNeverContainsContentBytes(t *testing.T) {
	payloads := []reflect.Type{
		reflect.TypeOf(SyncPayload{}),
		reflect.TypeOf(MetadataRecord{}),
		reflect.TypeOf(CollageHash{}),
		reflect.TypeOf(AttestationClaim{}),
		reflect.TypeOf(PeerProfile{}),
	}

	for _, pt := range payloads {
		for i := 0; i < pt.NumField(); i++ {
			f := pt.Field(i)
			fv := f.Type

			if _, ok := allowedSyncConcreteTypes[fv]; ok {
				continue
			}

			kindName, ok := allowedSyncFieldKinds[fv.Kind()]
			if !ok {
				t.Errorf("%s.%s is a %s, and no %s field may be added to the sync "+
					"payload without review: 7.17.4 says FULL CONTENT NEVER TRAVERSES "+
					"THIS PATH, and the only way that stops being true is quietly",
					pt.Name(), f.Name, fv.Kind(), fv.Kind())
				continue
			}

			if fv.Kind() == reflect.Slice {
				elem := fv.Elem()
				if _, named := allowedSyncConcreteTypes[elem]; named {
					continue
				}
				if !allowedSyncSliceElemTypes[elem] {
					t.Errorf("%s.%s is a slice of %s, which is not an allowed element "+
						"type: a byte slice is how content would cross a path that is "+
						"supposed to carry names and hashes, and at the KIND level []byte "+
						"is indistinguishable from []string",
						pt.Name(), f.Name, elem)
				}
			}
			_ = kindName
		}
	}
}

// A full content hash IS carried. The distinction is the whole point, and a guard
// that merely refused everything would pass the test above while breaking §7.17.4's
// "snapshot collage hashes".
func TestAFullContentHashIsCarriedButNoContentPathIs(t *testing.T) {
	// A real SHA-256 digest: 64 hex characters.
	digest := strings.Repeat("ab", 32)
	payload := SyncPayload{
		PayloadVersion: SyncPayloadVersion,
		SnapshotID:     uuid.New(),
		FromInstanceID: uuid.New(),
		CollageHashes: []CollageHash{{
			EntityID:  uuid.New(),
			Digest:    digest,
			Algorithm: "sha256",
		}},
	}

	require := func(err error, msg string, args ...any) {
		t.Helper()
		if err != nil {
			t.Fatalf(msg, args...)
		}
	}
	require(payload.Validate(), "a payload carrying a full SHA-256 collage hash must "+
		"be accepted: 7.17.4 says collage hashes cross this path, and they are what "+
		"lets a receiver prove a replica matches without holding the replica")

	// And the hash is a HASH, not a location. A digest that looks like a path is
	// refused even at the right length, because a peer must not be able to smuggle
	// an address through a field that looks like content identification.
	bad := payload
	bad.CollageHashes = []CollageHash{{
		EntityID:  uuid.New(),
		Digest:    "/var/lib/stashbox/collages/secret.jpg",
		Algorithm: "sha256",
	}}
	if err := bad.Validate(); err == nil {
		t.Error("a digest carrying a filesystem path must be refused: 7.17.4 carries " +
			"the hash of a collage, never a route to one")
	}

	// A digest of the WRONG LENGTH is refused, because a short digest compares
	// unequal against every real hash -- so accepting it lets a peer make the
	// receiver conclude content differs when it matches.
	short := payload
	short.CollageHashes = []CollageHash{{
		EntityID:  uuid.New(),
		Digest:    "abcd",
		Algorithm: "sha256",
	}}
	if err := short.Validate(); err == nil {
		t.Error("a 4-character digest must be refused: it compares unequal against " +
			"every real SHA-256, so accepting it would let a peer induce a false " +
			"'content differs' conclusion")
	}
}

// §7.17.4's four permitted kinds are all present and none is a fifth.
func TestTheSyncPayloadCarriesExactlyTheFourPermittedKinds(t *testing.T) {
	payload := SyncPayload{
		PayloadVersion: SyncPayloadVersion,
		SnapshotID:     uuid.New(),
		FromInstanceID: uuid.New(),
		Records: []MetadataRecord{{
			RecordID:     uuid.New(),
			EntityType:   "scene",
			EntityID:     uuid.New(),
			Signature:    "aabbccdd",
			SigningKeyID: uuid.New(),
			RecordedAt:   time.Now(),
		}},
		CollageHashes: []CollageHash{{
			EntityID: uuid.New(), Digest: strings.Repeat("ab", 32), Algorithm: "sha256",
		}},
		Attestations: []AttestationClaim{{
			AttestationID:      uuid.New(),
			AttestorInstanceID: uuid.New(),
			SubjectUserID:      uuid.New(),
			ClaimedLevel:       4,
			SupportingEventIDs: []uuid.UUID{uuid.New()},
			DecaysAt:           time.Now().Add(24 * time.Hour),
		}},
		Profiles: []PeerProfile{{
			InstanceID:        uuid.New(),
			CapabilityTags:    []string{"metadata", "snapshots", "quests"},
			TasteVectorDigest: strings.Repeat("cd", 32),
			ReportedAt:        time.Now(),
		}},
	}

	if err := payload.Validate(); err != nil {
		t.Fatalf("a payload carrying all four of 7.17.4's permitted kinds must be "+
			"accepted; it was refused: %v", err)
	}

	// A record with no signature is not a "signed metadata record", which is the
	// only kind the section permits.
	unsigned := payload
	unsigned.Records = []MetadataRecord{{
		RecordID:     uuid.New(),
		EntityType:   "scene",
		EntityID:     uuid.New(),
		SigningKeyID: uuid.New(),
	}}
	if err := unsigned.Validate(); err == nil {
		t.Error("an unsigned record must be refused: 7.17.4 says what crosses this " +
			"path is SIGNED metadata records")
	}
}

// §7.17.2: an attestation is a CLAIM, never a copy, and the events travel with it
// so the receiver can recompute. A claim with no events would be a second source of
// truth the receiver cannot audit.
func TestAnAttestationCrossesTheWireWithItsSupportingEvents(t *testing.T) {
	base := SyncPayload{
		PayloadVersion: SyncPayloadVersion,
		SnapshotID:     uuid.New(),
		FromInstanceID: uuid.New(),
		Attestations: []AttestationClaim{{
			AttestationID:      uuid.New(),
			AttestorInstanceID: uuid.New(),
			SubjectUserID:      uuid.New(),
			ClaimedLevel:       4,
			SupportingEventIDs: []uuid.UUID{uuid.New(), uuid.New()},
			DecaysAt:           time.Now().Add(time.Hour),
		}},
	}
	if err := base.Validate(); err != nil {
		t.Fatalf("an attestation with supporting events must be accepted; refused: %v", err)
	}

	noEvents := base
	noEvents.Attestations = []AttestationClaim{{
		AttestationID:      uuid.New(),
		AttestorInstanceID: uuid.New(),
		SubjectUserID:      uuid.New(),
		ClaimedLevel:       4,
		DecaysAt:           time.Now().Add(time.Hour),
	}}
	if err := noEvents.Validate(); err == nil {
		t.Error("an attestation citing no events must be refused: 7.17.2 says a peer " +
			"that stores the level without the events has adopted a second source of " +
			"truth it cannot audit")
	}

	noDecay := base
	noDecay.Attestations = []AttestationClaim{{
		AttestationID:      uuid.New(),
		AttestorInstanceID: uuid.New(),
		SubjectUserID:      uuid.New(),
		ClaimedLevel:       4,
		SupportingEventIDs: []uuid.UUID{uuid.New()},
	}}
	if err := noDecay.Validate(); err == nil {
		t.Error("an attestation with no decay moment must be refused: 7.17.2 requires " +
			"re-signing so a lapsed contributor's standing does not persist " +
			"indefinitely, and the receiver cannot guess when")
	}
}

// The taste profile crosses as a DIGEST, not as the vector. The vector would let
// every peer reconstruct an owner's taste profile -- the thing §7.18.5's anonymous
// level exists to withhold.
func TestTheTasteProfileCrossesAsADigestNotTheVector(t *testing.T) {
	payload := SyncPayload{
		PayloadVersion: SyncPayloadVersion,
		SnapshotID:     uuid.New(),
		FromInstanceID: uuid.New(),
		Profiles: []PeerProfile{{
			InstanceID:        uuid.New(),
			CapabilityTags:    []string{"metadata"},
			TasteVectorDigest: strings.Repeat("ef", 32),
			ReportedAt:        time.Now(),
		}},
	}
	if err := payload.Validate(); err != nil {
		t.Fatalf("a peer profile carrying a taste digest must be accepted; refused: %v", err)
	}

	// A "digest" that is actually a vector -- comma-separated floats -- is refused by
	// the length check, which is the point: a vector has no fixed length.
	vector := payload
	vector.Profiles = []PeerProfile{{
		InstanceID:        uuid.New(),
		CapabilityTags:    []string{"metadata"},
		TasteVectorDigest: "0.1,0.2,0.3,0.4,0.5",
		ReportedAt:        time.Now(),
	}}
	if err := vector.Validate(); err == nil {
		t.Error("a taste profile carrying the VECTOR rather than a digest must be " +
			"refused: the vector lets every peer reconstruct an owner's taste profile")
	}
}

// The envelope refuses an unknown version rather than half-parsing, and bounds the
// collection sizes so a peer cannot aim a denial of service at the receiver.
func TestTheSyncEnvelopeRefusesUnknownVersionsAndUnboundedCollections(t *testing.T) {
	ok := SyncPayload{
		PayloadVersion: SyncPayloadVersion,
		SnapshotID:     uuid.New(),
		FromInstanceID: uuid.New(),
	}
	if err := ok.Validate(); err != nil {
		t.Fatalf("a well-formed payload must be accepted; refused: %v", err)
	}

	future := ok
	future.PayloadVersion = SyncPayloadVersion + 1
	if err := future.Validate(); err == nil {
		t.Error("an unknown payload version must be refused: refusing loudly is what " +
			"makes this instance's choice of format safe to make")
	}

	// The bounds are on the RECEIVER's side, which is the side that pays.
	huge := ok
	huge.Records = make([]MetadataRecord, MaxRecordsPerPayload+1)
	if err := huge.Validate(); err == nil {
		t.Errorf("a payload of %d records must be refused: 7.17.4 makes the mesh "+
			"peer-to-peer, so the sender is not the operator running this instance",
			MaxRecordsPerPayload+1)
	}

	manyProfiles := ok
	manyProfiles.Profiles = make([]PeerProfile, MaxProfilesPerPayload+1)
	if err := manyProfiles.Validate(); err == nil {
		t.Error("too many peer profiles must be refused")
	}
}

// A capability tag is checked by MEMBERSHIP in this instance's closed set, not by
// the identification plane's IsSuspiciousValue pattern.
//
// This test exists because the pattern was wrong here, and the wrongness was
// MEASURED rather than argued:
//
//	IsSuspiciousValue("metadata")  == true
//	IsSuspiciousValue("search")    == false
//
// internalHostnames contains a bare "metadata" alongside the GCP metadata-service
// hostnames, so the most obvious capability name in §7.17.3 was refused by a
// profile. The shared guard is deliberately NOT weakened -- it guards free-text user
// descriptions in this same package, where substring matching is worth the false
// positives. A capability tag is different: the vocabulary is OURS.
func TestACapabilityTagIsCheckedByMembershipNotByPattern(t *testing.T) {
	// A POINTER, because Validate has a pointer receiver and calling it on a
	// non-addressable value is a compile error. Not worth contorting the helper's
	// return type for.
	base := func(tags ...string) *SyncPayload {
		return &SyncPayload{
			PayloadVersion: SyncPayloadVersion,
			SnapshotID:     uuid.New(),
			FromInstanceID: uuid.New(),
			Profiles: []PeerProfile{{
				InstanceID:        uuid.New(),
				CapabilityTags:    tags,
				TasteVectorDigest: strings.Repeat("ef", 32),
				ReportedAt:        time.Now(),
			}},
		}
	}

	// Every capability in §7.17.3's tier table, including the word that broke it.
	for tag := range KnownCapabilityTags {
		if err := base(tag).Validate(); err != nil {
			t.Errorf("capability %q is one of 7.17.3's own and must be accepted: %v", tag, err)
		}
	}
	if err := base("metadata").Validate(); err != nil {
		t.Errorf("the capability named in this specification must cross the wire: %v", err)
	}

	// An UNKNOWN tag is refused. Membership is STRICTER than the pattern would have
	// been: it also refuses a merely well-formed unfamiliar tag, which the pattern
	// would have allowed.
	for _, tag := range []string{"everything", "root", "admin", "content-bytes", "x"} {
		if err := base(tag).Validate(); err == nil {
			t.Errorf("capability %q is not in 7.17.3's set and must be refused: a peer "+
				"inventing a capability is not offering one this build can honour", tag)
		}
	}

	// A path in the tag position is refused by membership -- no path is a capability,
	// which is a stronger reason than "it looks like a path".
	if err := base("/etc/passwd").Validate(); err == nil {
		t.Error("a path in a capability tag must be refused")
	}

	// An empty tag is a slot that says nothing.
	if err := base("").Validate(); err == nil {
		t.Error("an empty capability tag must be refused")
	}
}

func TestTheSyncPayloadRoundTrips(t *testing.T) {
	original := SyncPayload{
		PayloadVersion: SyncPayloadVersion,
		SnapshotID:     uuid.Must(uuid.NewV7()),
		FromInstanceID: uuid.Must(uuid.NewV7()),
		Records: []MetadataRecord{{
			RecordID:     uuid.Must(uuid.NewV7()),
			EntityType:   "scene",
			EntityID:     uuid.Must(uuid.NewV7()),
			Signature:    "deadbeef",
			SigningKeyID: uuid.Must(uuid.NewV7()),
			RecordedAt:   time.Now().UTC().Truncate(time.Second),
		}},
		CollageHashes: []CollageHash{{
			EntityID:  uuid.Must(uuid.NewV7()),
			Digest:    strings.Repeat("0a", 32),
			Algorithm: "sha256",
		}},
		Attestations: []AttestationClaim{{
			AttestationID:      uuid.Must(uuid.NewV7()),
			AttestorInstanceID: uuid.Must(uuid.NewV7()),
			SubjectUserID:      uuid.Must(uuid.NewV7()),
			ClaimedLevel:       4,
			SupportingEventIDs: []uuid.UUID{uuid.Must(uuid.NewV7())},
			DecaysAt:           time.Now().UTC().Truncate(time.Second),
		}},
	}

	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshalling a sync payload: %v", err)
	}
	var got SyncPayload
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshalling a sync payload: %v", err)
	}

	if err := got.Validate(); err != nil {
		t.Fatalf("a payload that survived the round trip must still validate; it did not: %v", err)
	}
	if len(got.Records) != 1 || got.Records[0].Signature != "deadbeef" {
		t.Errorf("the record's signature did not survive the round trip: %+v", got.Records)
	}
	if len(got.CollageHashes) != 1 || got.CollageHashes[0].Digest != strings.Repeat("0a", 32) {
		t.Errorf("the collage hash did not survive the round trip: %+v", got.CollageHashes)
	}
	if len(got.Attestations) != 1 || got.Attestations[0].ClaimedLevel != 4 {
		t.Errorf("the attestation did not survive the round trip: %+v", got.Attestations)
	}
	if len(got.Attestations[0].SupportingEventIDs) != 1 {
		t.Error("the attestation's supporting events did not survive: the claim " +
			"without them is a level the receiver cannot re-derive")
	}
}
