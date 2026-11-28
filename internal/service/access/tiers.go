// Package access owns the ONE decision about how open this instance is.
// Every gate in the product calls Current() or one of the helpers here; no route
// recomputes the tier from MAU, and no config value is read by a second predicate.
package access

import (
	"sync/atomic"

	"github.com/stashapp/stash-box/internal/config"
)

// Policy is one row of the ladder. It is data so the DNA document can publish the
// exact table the gates enforce, rather than a prose summary that drifts from it.
type Policy struct {
	Name                  string `json:"name"`
	MinMAU                int    `json:"mau_min"`
	AnonymousRead         bool   `json:"anonymous_read"`
	Registration          string `json:"registration"`
	GuestWrites           bool   `json:"guest_writes"`
	VoteMinLevel          int    `json:"vote_min_level"`
	EditMinLevel          int    `json:"edit_min_level"`
	UploadMinLevel        int    `json:"upload_min_level"`
	APIKeyMinLevel        int    `json:"api_key_min_level"`
	Moderation            string `json:"moderation"`
	GuestUploadQuarantine bool   `json:"guest_upload_quarantine"`
}

// Policies is the closed ladder. Index == tier number.
var Policies = []Policy{
	{Name: "open", MinMAU: 0, AnonymousRead: true, Registration: "open", GuestWrites: true,
		VoteMinLevel: 0, EditMinLevel: 0, UploadMinLevel: 0, APIKeyMinLevel: 0,
		Moderation: "owner+trusted", GuestUploadQuarantine: true},
	{Name: "accounted", MinMAU: 50, AnonymousRead: true, Registration: "account", GuestWrites: false,
		VoteMinLevel: 1, EditMinLevel: 1, UploadMinLevel: 1, APIKeyMinLevel: 2,
		Moderation: "owner+trusted", GuestUploadQuarantine: true},
	{Name: "trusted", MinMAU: 200, AnonymousRead: true, Registration: "invite", GuestWrites: false,
		VoteMinLevel: 2, EditMinLevel: 2, UploadMinLevel: 2, APIKeyMinLevel: 3,
		Moderation: "jury", GuestUploadQuarantine: false},
}

func PolicyFor(tier int) Policy {
	if tier < 0 || tier >= len(Policies) {
		return Policies[0]
	}
	return Policies[tier]
}

func TierName(tier int) string { return PolicyFor(tier).Name }

type Thresholds struct {
	Up1   int `json:"tier_1_at"`
	Up2   int `json:"tier_2_at"`
	Down1 int `json:"tier_1_exit_at"`
	Down2 int `json:"tier_2_exit_at"`
	Dwell int `json:"dwell_days"`
}

func CurrentThresholds() Thresholds {
	return Thresholds{
		Up1: config.GetAccessTier1At(), Up2: config.GetAccessTier2At(),
		Down1: config.GetAccessTier1ExitAt(), Down2: config.GetAccessTier2ExitAt(),
		Dwell: config.GetAccessTierDwellDays(),
	}
}

// CandidateTier is the tier this MAU would select with no dwell. Upward moves use the
// upper thresholds; downward moves use the lower ones, so a site at 45 does not flap.
func CandidateTier(current, mau int, t Thresholds) int {
	next := current
	if next < 1 && mau >= t.Up1 {
		next = 1
	}
	if next < 2 && mau >= t.Up2 {
		next = 2
	}
	// "Down at 180/40" means AT OR BELOW that number, the mirror of "up at
	// 50/200". A large drop walks both steps: a tier that no longer has the
	// activity for tier 1 should not sit at tier 1 because it skipped one.
	if next == 2 && mau <= t.Down2 {
		next = 1
	}
	if next == 1 && mau <= t.Down1 {
		next = 0
	}
	return next
}

// Current is the active tier, set at startup and refreshed daily. It never recomputes
// from config: a config edit takes effect on the next daily run, which is the only
// way the published tier and the enforced tier can be the same number.
func Current() int { return int(currentTier.Load()) }

func GuestWritesAllowed() bool { return Current() == 0 && config.GetPublicAccess() }
func RegistrationClosed() bool { return Current() >= 2 }

var currentTier atomic.Int32
