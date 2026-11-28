// Package access owns the ONE decision about how open this instance is.
// Every gate in the product calls Current() or one of the helpers here; the
// ladder itself is file-backed config, not a compiled table.
package access

import (
	"strconv"
	"sync/atomic"
	"time"

	"github.com/stashapp/stash-box/internal/config"
)

// Policy is the config row itself. One struct, read by the gates and published by DNA.
type Policy = config.AccessTierConfig

func Policies() []Policy { return config.GetAccessTiers() }

func PolicyFor(tier int) Policy {
	rows := Policies()
	if len(rows) == 0 {
		return Policy{}
	}
	if tier < 0 || tier >= len(rows) {
		return rows[0]
	}
	return rows[tier]
}

func TierName(tier int) string { return PolicyFor(tier).Name }

type Boundary struct {
	Up   int `json:"up_at"`
	Down int `json:"down_at"`
}

func Boundaries() []Boundary {
	rows := Policies()
	out := make([]Boundary, 0, max(0, len(rows)-1))
	for i := 1; i < len(rows); i++ {
		out = append(out, Boundary{Up: rows[i].UpAt, Down: rows[i].DownAt})
	}
	return out
}

type Rules struct {
	Enabled      bool
	ForcedTier   int
	ForcedReason string
	ForcedUntil  string
	WindowDays   int
	DwellDays    int
	Signal       string
	AgeGate      string
	Boundaries   []Boundary
	Source       string // computed | forced | frozen
}

// CurrentPolicy is the row whose trust minimums and guest rules are in force.
// A forced tier wins; otherwise the last computed state decides.
func CurrentPolicy() Policy {
	forced := config.EffectiveForcedTier(time.Now())
	if forced >= 0 {
		return PolicyFor(forced)
	}
	return PolicyFor(CurrentState().Tier)
}

func CurrentRules() Rules {
	a := config.GetAccessConfig()
	forced := config.EffectiveForcedTier(time.Now())
	source := "computed"
	if forced >= 0 {
		source = "forced"
	} else if !a.Enabled {
		source = "frozen"
	}
	return Rules{
		Enabled: a.Enabled, ForcedTier: forced,
		ForcedReason: a.ForcedTierReason, ForcedUntil: a.ForcedTierUntil,
		WindowDays: a.WindowDays, DwellDays: a.DwellDays,
		Signal: a.ActivitySignal, AgeGate: config.GetAgeGate(),
		Boundaries: Boundaries(), Source: source,
	}
}

// CandidateTier walks any number of boundaries. Upward uses Up, downward uses
// Down, and a large drop reaches the correct tier in one pass.
func CandidateTier(current, mau int, boundaries []Boundary) int {
	next := current
	if next < 0 {
		next = 0
	}
	if next > len(boundaries) {
		next = len(boundaries)
	}
	for next < len(boundaries) && mau >= boundaries[next].Up {
		next++
	}
	for next > 0 && mau <= boundaries[next-1].Down {
		next--
	}
	return next
}

func Current() int { return int(currentTier.Load()) }

// The last configured tier is the admission-closed tier, whatever its name.
func RegistrationClosed() bool { return Current() >= len(Policies())-1 }

func GuestWritesAllowed() bool {
	return PolicyFor(Current()).GuestWrites && config.GetPublicAccess()
}

// MAUDefinition is the ONE sentence describing the configured signal. The
// measurement dispatcher and the DNA document both call it.
func MAUDefinition(signal string, windowDays int) string {
	window := strconv.Itoa(windowDays)
	switch signal {
	case "api_activity":
		return "Distinct non-bot accounts whose last authenticated API call " +
			"(users.last_api_call) falls in the trailing " + window +
			" days; writes and signups excluded."
	case "signups":
		return "Distinct non-bot accounts created in the trailing " + window +
			" days; returning writers excluded."
	default:
		return "Distinct non-bot accounts with at least one row in edits, edit_votes or " +
			"trust_events in the trailing " + window +
			" days; guest writes, reads and bots excluded."
	}
}

var currentTier atomic.Int32
