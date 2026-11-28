// Package gates is the single registry of policy restrictions this build knows
// how to refuse. DNA publishes exactly this registry; it never hand-writes an
// enforcement block from a separate struct.
package gates

import (
	"fmt"
	"sort"
	"sync"
)

type Gate struct {
	Name       string
	Enforced   bool
	EnforcedBy string
}

var (
	mu       sync.RWMutex
	registry = map[string]Gate{
		"anonymous_read":          {Name: "anonymous_read", Enforced: true, EnforcedBy: "auth.IsRole"},
		"registration":            {Name: "registration", Enforced: true, EnforcedBy: "validateInviteKey"},
		"guest_writes":            {Name: "guest_writes", EnforcedBy: "planned: GS-1 guest identities"},
		"vote_min_level":          {Name: "vote_min_level", EnforcedBy: "planned: trust gate"},
		"edit_min_level":          {Name: "edit_min_level", EnforcedBy: "planned: trust gate"},
		"upload_min_level":        {Name: "upload_min_level", EnforcedBy: "planned: trust gate"},
		"api_key_min_level":       {Name: "api_key_min_level", EnforcedBy: "planned: trust gate"},
		"moderation":              {Name: "moderation", EnforcedBy: "planned: GS-5 juries"},
		"guest_upload_quarantine": {Name: "guest_upload_quarantine", EnforcedBy: "planned: GS-1 guest identities"},
	}
)

// MarkEnforced records the call site that actually refuses a request. It is
// idempotent and is called from the gate itself, not from DNA formatting.
func MarkEnforced(name, enforcedBy string) {
	mu.Lock()
	defer mu.Unlock()
	g := registry[name]
	g.Name, g.Enforced, g.EnforcedBy = name, true, enforcedBy
	registry[name] = g
}

// SetEnforced is the mutation hook for tests and incident tooling. Production
// callers should use MarkEnforced; this exists so a probe can prove DNA follows
// the registry by changing one row.
func SetEnforced(name string, enforced bool) {
	mu.Lock()
	defer mu.Unlock()
	g := registry[name]
	g.Name, g.Enforced = name, enforced
	registry[name] = g
}

func IsEnforced(name string) bool {
	mu.RLock()
	defer mu.RUnlock()
	return registry[name].Enforced
}

func Snapshot() map[string]Gate {
	mu.RLock()
	defer mu.RUnlock()
	out := make(map[string]Gate, len(registry))
	for name, gate := range registry {
		out[name] = gate
	}
	return out
}

// Validate refuses a DNA document whose registry has drifted outside the known
// vocabulary. A typo in DNA must not silently become a new gate nobody enforces.
func Validate(names []string) error {
	mu.RLock()
	defer mu.RUnlock()
	var unknown []string
	for _, name := range names {
		if _, ok := registry[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return fmt.Errorf("unknown gate names in policy registry: %v", unknown)
	}
	return nil
}
