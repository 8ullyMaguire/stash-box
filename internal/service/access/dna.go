package access

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/gates"
)

// Enforcement separates what DNA publishes from what the binary refuses.
// Trust minimums and guest writes are recorded policy, not enforced gates.
type Enforcement struct {
	AnonymousRead         bool `json:"anonymous_read"`
	Registration          bool `json:"registration"`
	GuestWrites           bool `json:"guest_writes"`
	VoteMinLevel          bool `json:"vote_min_level"`
	EditMinLevel          bool `json:"edit_min_level"`
	UploadMinLevel        bool `json:"upload_min_level"`
	APIKeyMinLevel        bool `json:"api_key_min_level"`
	Moderation            bool `json:"moderation"`
	GuestUploadQuarantine bool `json:"guest_upload_quarantine"`
}

// Enforcement is a VIEW of gates.Snapshot(). There is no second hand-written
// list of what this build refuses; editing the registry changes DNA.
func CurrentEnforcement() Enforcement {
	snap := gates.Snapshot()
	return Enforcement{
		AnonymousRead:         snap["anonymous_read"].Enforced,
		Registration:          snap["registration"].Enforced,
		GuestWrites:           snap["guest_writes"].Enforced,
		VoteMinLevel:          snap["vote_min_level"].Enforced,
		EditMinLevel:          snap["edit_min_level"].Enforced,
		UploadMinLevel:        snap["upload_min_level"].Enforced,
		APIKeyMinLevel:        snap["api_key_min_level"].Enforced,
		Moderation:            snap["moderation"].Enforced,
		GuestUploadQuarantine: snap["guest_upload_quarantine"].Enforced,
	}
}

// Fingerprint is served by GET /dna.json. GeneratedAt is OUTSIDE the document: a
// timestamp inside the digest would make an unchanged instance look different every run.
type Fingerprint struct {
	Version          int         `json:"version"`
	Instance         string      `json:"instance"`
	InstanceID       string      `json:"instance_id"`
	IdentityDeclared bool        `json:"identity_declared"`
	Digest           string      `json:"digest"`
	Document         string      `json:"document"`
	GeneratedAt      time.Time   `json:"generated_at"`
	State            StateView   `json:"state"`
	Tiers            []Policy    `json:"tiers"`
	Enforcement      Enforcement `json:"enforcement"`
}

type StateView struct {
	MAU           int64      `json:"mau"`
	Since         time.Time  `json:"since"`
	WindowDays    int        `json:"window_days"`
	Signal        string     `json:"activity_signal"`
	Source        string     `json:"tier_source"`
	ActiveTier    string     `json:"active_tier"`
	Boundaries    []Boundary `json:"boundaries"`
	MAUDefinition string     `json:"mau_definition"`
}

// document is a STRUCT, not a map: field order is the canonical byte order.
type document struct {
	Version           int         `json:"version"`
	Instance          string      `json:"instance"`
	InstanceID        string      `json:"instance_id"`
	IdentityDeclared  bool        `json:"identity_declared"`
	WindowDays        int         `json:"window_days"`
	Signal            string      `json:"activity_signal"`
	Source            string      `json:"tier_source"`
	ForcedTierReason  string      `json:"forced_tier_reason,omitempty"`
	ForcedTierUntil   string      `json:"forced_tier_until,omitempty"`
	MAU               int64       `json:"mau"`
	MAUDefinition     string      `json:"mau_definition"`
	ActiveTier        string      `json:"active_tier"`
	Boundaries        []Boundary  `json:"boundaries"`
	EmailVerification bool        `json:"email_verification_required"`
	AgeGate           string      `json:"age_gate"`
	Consent           string      `json:"consent"`
	Enforcement       Enforcement `json:"enforcement"`
	Tiers             []Policy    `json:"tiers"`
}

const Version = 1

func (s *Service) Fingerprint() Fingerprint {
	state := CurrentState()
	rules := CurrentRules()
	definition := MAUDefinition(rules.Signal, rules.WindowDays)
	enforcementValue := CurrentEnforcement()
	instanceID := config.GetInstanceID()
	doc := document{
		Version: Version, Instance: config.GetHostURL(),
		InstanceID: instanceID, IdentityDeclared: instanceID != "",
		WindowDays: rules.WindowDays, Signal: rules.Signal, Source: rules.Source,
		ForcedTierReason: rules.ForcedReason, ForcedTierUntil: rules.ForcedUntil,
		MAU: state.MAU, MAUDefinition: definition,
		ActiveTier: TierName(state.Tier), Boundaries: rules.Boundaries,
		EmailVerification: config.GetRequireActivation(),
		AgeGate:           rules.AgeGate, Consent: "required_for_write",
		Enforcement: enforcementValue, Tiers: Policies(),
	}
	canonical, err := json.Marshal(doc)
	if err != nil {
		panic(err) // a struct of scalars and slices cannot fail; a panic is a broken invariant
	}
	sum := sha256.Sum256(canonical)

	return Fingerprint{
		Version: Version, Instance: doc.Instance,
		InstanceID: instanceID, IdentityDeclared: instanceID != "",
		Digest: hex.EncodeToString(sum[:]), Document: string(canonical),
		GeneratedAt: time.Now().UTC(),
		State: StateView{
			MAU: state.MAU, Since: state.Since, WindowDays: rules.WindowDays,
			Signal: rules.Signal, Source: rules.Source,
			ActiveTier: TierName(state.Tier), Boundaries: rules.Boundaries,
			MAUDefinition: definition,
		},
		Tiers: Policies(), Enforcement: enforcementValue,
	}
}
