// Reputation attestations: the rules of honouring one. Phase 4 Step 3
// (SPEC §7.17.2).
//
// Pure functions, no I/O. The DB-backed half is attestation.go.
//
// §7.17.2 states the property this whole mechanism exists to keep:
//
//	"The attested level is a claim, never a copy -- and the distinction is the
//	 whole safety property of the mechanism."
//
// An attestation says "I believe this user is level 4". It does not say "this
// user is level 4". Everything below follows from refusing to treat the first as
// the second.

package instance

import (
	"bytes"
	"encoding/json"
	"errors"
	"time"

	"github.com/gofrs/uuid"
)

// Claim is what an attestor asserts about a subject's standing.
//
// A STRUCT, not a free-form map, and the fields are named after §7.17.2's own
// example: "instance A attests that user U is level 4, has contribution score
// 12,340, and holds active vanguard status". Decoding into a struct means a
// receiver reads named fields, and a claim carrying an unknown key is rejected by
// DisallowUnknownFields rather than silently ignored -- an attestation whose
// "vanguard" field is misspelled would otherwise parse as a claim of FALSE, and
// a receiver that cannot tell "not a vanguard" from "we misread the vanguard flag"
// is exactly the compromised-reader failure §7.17.2 warns about.
type Claim struct {
	Level             int   `json:"level"`
	ContributionScore int64 `json:"contribution_score"`
	Vanguard          bool  `json:"vanguard"`
}

// Decision is a receiver's stance on one attestor's attestations (§7.17.2:
// "accept, weight, or reject").
type Decision string

const (
	// DecisionAccept honours the attestation at full local weight.
	DecisionAccept Decision = "accept"
	// DecisionWeight honours it, multiplied by Policy.Weight.
	DecisionWeight Decision = "weight"
	// DecisionReject ignores it. Distinct from a weight of 0: this is a stance
	// somebody took.
	DecisionReject Decision = "reject"
)

// Policy is one receiver's stance toward one attestor.
type Policy struct {
	ID       uuid.UUID
	Receiver uuid.UUID
	Attestor uuid.UUID
	Decision Decision
	// Weight is set only for DecisionWeight; nil otherwise.
	Weight *float64
	// Rationale is why. Never empty — §7.17.2 makes honouring a policy decision,
	// and an unexplainable policy is unauditable.
	Rationale string
}

// Errors for attestation handling. Sentinels so a caller can distinguish "you
// sent something invalid" from "the database refused", and so tests assert on the
// class rather than on message text.
var (
	// ErrNoPolicy is returned when a receiver has no policy for an attestor.
	//
	// NOT "treat it as accept". §7.17.2 requires that honouring is "policy,
	// per-receiver, and never automatic", so an absent policy means the attestor
	// is not honoured — there is no implicit trust in the mesh, because an
	// implicit accept is an escalation path for any instance that can reach the
	// database.
	ErrNoPolicy = errors.New("instance: no attestation policy for this attestor")

	// ErrAttestationNotHonoured covers expired and revoked attestations. One
	// error for both because the caller's response is identical — it does not
	// honour the claim — and distinguishing them in the error would leak whether a
	// claim was withdrawn or merely aged out.
	ErrAttestationNotHonoured = errors.New("instance: attestation is not honoured")

	// ErrAttestationWithoutEvents is returned when an attestation cites no
	// supporting events. §7.17.2's hard rule: an attestation without the rows to
	// re-derive it is a second source of truth the receiver cannot audit.
	ErrAttestationWithoutEvents = errors.New("instance: attestation cites no supporting events")
)

// Attestation is one stored claim.
type Attestation struct {
	ID                  uuid.UUID
	AttestingInstanceID uuid.UUID
	SubjectUserID       uuid.UUID
	SubjectInstanceID   uuid.UUID
	Claim               Claim
	SupportingEventIDs  []int64
	IssuedAt            time.Time
	ExpiresAt           time.Time
	Signature           string
	RevokedAt           *time.Time
}

// Live reports whether the attestation is in force at now.
//
// Revocation and expiry are independent, and both must be checked: §7.17.2
// requires that "attestation weight decays and requires re-signing, so a lapsed
// contributor's standing does not persist indefinitely", which is expiry, and that
// disagreement is arbitrable by a steward, which requires a withdrawn claim to
// stay visible.
//
// The expiry boundary is inclusive-at-expiry, matching peer_relationships: an
// attestation is in force strictly BEFORE expires_at.
func (a Attestation) Live(now time.Time) bool {
	if a.RevokedAt != nil {
		return false
	}
	return now.Before(a.ExpiresAt)
}

// LiveFor reports whether the attestation is in force AND permitted by the
// receiver's policy.
//
// Order matters for which error comes back, and the order is the safe one:
// liveness FIRST, then policy. A receiver must not learn anything about its own
// policy towards an attestor from the handling of an attestation that is not
// even live — "you reject them anyway" is information, and returning the policy
// error for a revoked attestation would hand it out for free.
//
// PERMITTED IS AN ALLOW-LIST, not a `!= reject` test. Only `accept` and `weight`
// permit; everything else — reject, an unrecognised decision string, an empty
// one — is refused. The permissive form reads the same for the three named
// decisions and differs for the fourth case, which is exactly the one that
// arrives by accident: a policy row written by a newer version of this software,
// or by hand. Fail-closed on an unclassified decision is the same reasoning as
// TierRank returning 0 for an unknown tier, and refusing it here is what keeps a
// future decision value from being honoured by every older receiver in the mesh.
func (a Attestation) LiveFor(now time.Time, p *Policy) (bool, error) {
	if !a.Live(now) {
		return false, ErrAttestationNotHonoured
	}
	// Refused here too, with the DEDICATED sentinel rather than
	// ErrAttestationNotHonoured: "your claim cites nothing" and "we do not accept
	// this attestor" are different answers to give, and collapsing them would hide
	// a malformed attestation behind what looks like ordinary policy. Liveness
	// proper (revocation, expiry) stays a separate question -- see the test named
	// TestAnAttestationWithoutSupportingEventsIsRefused, which pins that a
	// liveness check alone reports no error.
	if len(a.SupportingEventIDs) == 0 {
		return false, ErrAttestationWithoutEvents
	}
	if p == nil {
		// No policy means not honoured, NOT honoured-by-default.
		return false, ErrNoPolicy
	}
	switch p.Decision {
	case DecisionAccept, DecisionWeight:
		return true, nil
	default:
		// DecisionReject and anything unclassified.
		return false, ErrAttestationNotHonoured
	}
}

// EffectiveWeight is the multiplier this attestation carries at this receiver.
//
// 1.0 for `accept`, p.Weight for `weight`, and never above 1.0 — the bound is
// schema-enforced on the policy row AND re-checked here, because a multiplier
// above 1 would let a remote attestation outrank a local vote, which is the one
// thing §7.17.2's per-receiver weighting must never do.
//
// An expired or revoked attestation weighs NOTHING rather than erroring here, so
// a caller summing several attestations does not have to check each one first;
// liveness is reported by Live and enforced by LiveFor.
func (a Attestation) EffectiveWeight(now time.Time, p *Policy) float64 {
	if !a.Live(now) {
		return 0
	}
	// THE HARD RULE, and it is checked here as well as in Issue() and in the
	// schema's reputation_attestations_must_cite_events. A claim citing no events
	// is not a weak claim, it is an UNVERIFIABLE one: §7.17.2 forbids a receiver
	// from treating an attestation as authoritative, and a receiver that keeps a
	// level without the rows to re-derive it "has adopted a second source of truth
	// it cannot audit". There is no weight at which that becomes acceptable --
	// weight says how much to trust a checkable claim, and there is no check here.
	//
	// This was a real hole, not a hypothetical one: the test
	// TestAnAttestationWithoutSupportingEventsIsRefused found it returning 1.0
	// under an accept policy. EffectiveWeight is the function a caller sums over
	// several attestations without checking each one first, so anything it fails
	// to refuse is honoured by default.
	if len(a.SupportingEventIDs) == 0 {
		return 0
	}
	if p == nil {
		return 0
	}
	switch p.Decision {
	case DecisionAccept:
		return 1
	case DecisionWeight:
		if p.Weight == nil {
			// decision=weight with no weight is impossible in the schema (the
			// CHECK couples them). Fail closed rather than returning 1 here: a
			// future value or a hand-edited row must not become a grant.
			return 0
		}
		w := *p.Weight
		// Re-clamped at 1. A weight above 1 in the row would make a remote claim
		// outrank a local one, so the guard is duplicated in Go even though the
		// schema forbids it: this is the value that decides whether a remote
		// attestation can outweigh local evidence.
		if w > 1 {
			return 1
		}
		if w <= 0 {
			// Also schema-forbidden. Zero here would be "rejected", which the
			// decision field is for, so a non-positive weight is treated as
			// no policy at all rather than as an implicit reject.
			return 0
		}
		return w
	default: // DecisionReject, and anything unrecognised
		return 0
	}
}

// DecodeClaim parses a stored claim.
//
// DisallowUnknownFields, for the reason on the Claim type: an unrecognised key
// means the attestor sent something this receiver does not understand, and
// silently dropping it produces a claim that reads as authoritative while missing
// the field that mattered.
func DecodeClaim(raw []byte) (Claim, error) {
	var c Claim
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Claim{}, err
	}
	return c, nil
}
