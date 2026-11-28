package access

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/stashapp/stash-box/internal/config"
)

// Fingerprint is served by GET /dna.json. GeneratedAt is OUTSIDE the document: a
// timestamp inside the digest would make an unchanged instance look different every run.
type Fingerprint struct {
	Version     int       `json:"version"`
	Instance    string    `json:"instance"`
	Digest      string    `json:"digest"`
	Document    string    `json:"document"`
	GeneratedAt time.Time `json:"generated_at"`
	State       StateView `json:"state"`
	Tiers       []Policy  `json:"tiers"`
}

type StateView struct {
	MAU           int64      `json:"mau"`
	Since         time.Time  `json:"since"`
	WindowDays    int        `json:"window_days"`
	ActiveTier    string     `json:"active_tier"`
	Thresholds    Thresholds `json:"thresholds"`
	MAUDefinition string     `json:"mau_definition"`
}

// document is a STRUCT, not a map: field order is the canonical byte order.
type document struct {
	Version           int        `json:"version"`
	Instance          string     `json:"instance"`
	WindowDays        int        `json:"window_days"`
	MAU               int64      `json:"mau"`
	MAUDefinition     string     `json:"mau_definition"`
	ActiveTier        string     `json:"active_tier"`
	Thresholds        Thresholds `json:"thresholds"`
	EmailVerification bool       `json:"email_verification_required"`
	AgeGate           string     `json:"age_gate"`
	Consent           string     `json:"consent"`
	Tiers             []Policy   `json:"tiers"`
}

const Version = 1

const mauDefinition = "Distinct non-bot accounts with at least one row in edits, edit_votes or " +
	"trust_events in the trailing 30 days; guest writes, reads and bot accounts excluded."

func (s *Service) Fingerprint() Fingerprint {
	state := CurrentState()
	doc := document{
		Version: Version, Instance: config.GetHostURL(),
		WindowDays: WindowDays, MAU: state.MAU, MAUDefinition: mauDefinition,
		ActiveTier: TierName(state.Tier), Thresholds: CurrentThresholds(),
		EmailVerification: config.GetRequireActivation(),
		AgeGate:           "required", Consent: "required_for_write",
		Tiers: Policies,
	}
	canonical, err := json.Marshal(doc)
	if err != nil {
		panic(err) // a struct of scalars cannot fail; a panic here is a broken invariant
	}
	sum := sha256.Sum256(canonical)

	return Fingerprint{
		Version: Version, Instance: doc.Instance,
		Digest: hex.EncodeToString(sum[:]), Document: string(canonical),
		GeneratedAt: time.Now().UTC(),
		State: StateView{
			MAU: state.MAU, Since: state.Since, WindowDays: WindowDays,
			ActiveTier: TierName(state.Tier), Thresholds: CurrentThresholds(),
			MAUDefinition: mauDefinition,
		},
		Tiers: Policies,
	}
}
