// Peer relationship tiers and their capabilities. Phase 4 Step 2 (SPEC §7.17.3).
//
// Pure functions, no I/O. Separated from relationships.go (the DB-backed
// service) for the reason the repo already records twice in its mutation
// notes: a rule and its call site fail differently, and a unit test of the rule
// cannot see what the caller passed in. Tier vocabulary and the capability
// mapping live here with nothing else, so they are testable on their own AND
// reachable from the service.
//
// The tier vocabulary is transcribed from SPEC §7.17.3's table, and a
// transcription is exactly what drifts: a tier added to the Go map and not to the
// migration's CHECK would guard a state no peer row can hold, which reads as
// working code. TestTierVocabularyMatchesTheSchemaConstraint exists so that
// divergence fails.

package instance

import (
	"errors"
	"time"

	"github.com/gofrs/uuid"
	"github.com/jackc/pgx/v5/pgtype"
)

// Tier is a peering tier per SPEC §7.17.3.
//
// The four values are the SPEC's. Their ORDER in AllTiers is capability order and
// is load-bearing, because TierRank derives from it: appending a new tier to the
// end of a capability-ordered list silently makes it the most capable tier in
// the mesh, so a new tier has to be placed deliberately.
type Tier string

const (
	// TierFull permits metadata, snapshots, content, quests and ranked discovery.
	TierFull Tier = "full"
	// TierMetadata permits everything except content.
	TierMetadata Tier = "metadata"
	// TierDiscovery permits read-only metadata and ranked discovery.
	TierDiscovery Tier = "discovery"
	// TierRelay permits nothing to be read. It routes and syncs.
	TierRelay Tier = "relay"
)

// AllTiers is every tier, in capability order.
var AllTiers = []Tier{TierFull, TierMetadata, TierDiscovery, TierRelay}

// Capability is one thing a tier may permit.
type Capability string

const (
	CapMetadata         Capability = "metadata"
	CapMetadataReadOnly Capability = "metadata_read_only"
	CapSnapshots        Capability = "snapshots"
	CapContent          Capability = "content"
	CapQuests           Capability = "quests"
	CapRankedDiscovery  Capability = "ranked_discovery"
)

// tierCapabilities is SPEC §7.17.3's table, transcribed.
//
// An explicit allow-list per tier, NOT a bitmask. A bitmask reads well for
// "can this peer do quests" and badly for "what can this tier NOT do", which
// becomes full-mask-minus-one -- the shape that silently grants something. With
// an allow-list the relay row is visibly empty.
var tierCapabilities = map[Tier][]Capability{
	// "Full peer | yes | yes | yes | yes | yes"
	TierFull: {CapMetadata, CapSnapshots, CapContent, CapQuests, CapRankedDiscovery},
	// "Metadata peer | yes | yes | no | yes | yes"
	TierMetadata: {CapMetadata, CapSnapshots, CapQuests, CapRankedDiscovery},
	// "Discovery peer | read | no | no | no | yes"
	TierDiscovery: {CapMetadataReadOnly, CapRankedDiscovery},
	// "Relay peer | no | no | no | no | no"
	TierRelay: {},
}

// tierRank orders tiers by capability: full > metadata > discovery > relay.
var tierRank = map[Tier]int{
	TierFull: 4, TierMetadata: 3, TierDiscovery: 2, TierRelay: 1,
}

// Capabilities returns what the tier permits.
//
// A fresh slice, not the map's: the map is package-level, and a caller that
// appended to the returned slice would corrupt it for every later caller.
//
// An UNKNOWN tier returns nil, not everything. A peer row cannot hold an unknown
// tier (the migration's CHECK forbids it), so this is reachable only from a test
// or from a value added to the Go side first — and the only safe reading of a
// capability nobody has classified is none.
func (t Tier) Capabilities() []Capability {
	caps, ok := tierCapabilities[t]
	if !ok {
		return nil
	}
	out := make([]Capability, len(caps))
	copy(out, caps)
	return out
}

// Allows reports whether the tier permits the capability.
func (t Tier) Allows(c Capability) bool {
	for _, permitted := range t.Capabilities() {
		if permitted == c {
			return true
		}
	}
	return false
}

// TierRank returns the tier's capability rank; higher is more capable.
//
// An unknown tier ranks 0 — which is what a map miss already returns, so no `ok`
// check is needed, and lowest is the correct reading of a value nobody has
// classified. This is the one place where the permissive answer (treat unknown
// as most capable) and the correct answer differ.
func TierRank(t Tier) int { return tierRank[t] }

// AtLeast reports whether t is at least as capable as want.
//
// Compares RANK, not strings: alphabetically "discovery" < "full" < "metadata" <
// "relay", so comparing the tier strings would rank a relay peer ABOVE a full
// peer — and the tier names are the SPEC's, so that ordering is not fixable by
// renaming.
func AtLeast(t, want Tier) bool { return TierRank(t) >= TierRank(want) }

// KnownTier reports whether t is one of the four tiers in SPEC §7.17.3.
func KnownTier(t Tier) bool {
	_, ok := tierRank[t]
	return ok
}

// TierVocabulary returns every tier string. For the test that checks this file
// against the schema's CHECK, which is the only place the two can be compared.
func TierVocabulary() []string {
	out := make([]string, 0, len(AllTiers))
	for _, t := range AllTiers {
		out = append(out, string(t))
	}
	return out
}

// Relationship is one peer relationship: a signed, revocable agreement about how
// closely two instances peer (SPEC §7.17.3).
type Relationship struct {
	ID                 uuid.UUID
	LocalInstanceID    uuid.UUID
	RemotePeerID       uuid.UUID
	Tier               Tier
	AgreementSignature string
	EstablishedAt      time.Time
	// RevokedAt non-nil means either side ended the agreement.
	RevokedAt *time.Time
	// AgreementExpiresAt non-nil means the signed handshake has lapsed.
	AgreementExpiresAt *time.Time
}

// Live reports whether the relationship is in force at now.
//
// Two independent conditions. Expiry is NOT revocation: an expired agreement is a
// handshake that aged out, and conflating them would make an operator reading the
// log believe a peer had been deliberately cut.
func (r Relationship) Live(now time.Time) bool {
	if r.RevokedAt != nil {
		return false
	}
	if r.AgreementExpiresAt != nil && !now.Before(*r.AgreementExpiresAt) {
		return false
	}
	return true
}

// Capabilities returns what the relationship's tier permits.
func (r Relationship) Capabilities() []Capability { return r.Tier.Capabilities() }

// ErrInvalidRelationship is returned for a relationship that must not be
// recorded. Declared as a sentinel so callers can distinguish "you asked for
// something impossible" from "the database refused", and so the unit tests can
// assert on the class rather than on message text.
var ErrInvalidRelationship = errors.New("instance: invalid peer relationship")

// pgTime converts a nullable timestamptz to a *time.Time.
//
// The nil case matters: a zero time.Time would read as an expiry in 1 AD and a
// revocation in 1 AD, turning "never set" into "always expired".
func pgTime(ts pgtype.Timestamptz) *time.Time {
	if !ts.Valid {
		return nil
	}
	t := ts.Time
	return &t
}

// pgTimePtr converts a *time.Time to a nullable timestamptz.
func pgTimePtr(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *t, Valid: true}
}
