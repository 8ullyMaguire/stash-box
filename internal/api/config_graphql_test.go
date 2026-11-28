package api

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stashapp/stash-box/internal/service/access"
)

func TestStashBoxConfigPolicy(t *testing.T) {
	cfg, err := (&queryResolver{}).GetConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	rules := access.CurrentRules()
	if cfg.AgeGate != rules.AgeGate || cfg.ActivitySignal != rules.Signal ||
		cfg.WindowDays != rules.WindowDays || cfg.TierSource != rules.Source {
		t.Fatalf("config did not publish the current rules: %+v", cfg)
	}

	var tiers []access.Policy
	if err := json.Unmarshal([]byte(cfg.AccessTiers), &tiers); err != nil {
		t.Fatalf("access_tiers is not JSON: %v", err)
	}
	if len(tiers) != len(access.Policies()) {
		t.Fatalf("published %d tiers, want %d", len(tiers), len(access.Policies()))
	}

	var enforcement map[string]bool
	if err := json.Unmarshal([]byte(cfg.Enforcement), &enforcement); err != nil {
		t.Fatalf("enforcement is not JSON: %v", err)
	}
	if !enforcement["anonymous_read"] || !enforcement["vote_min_level"] || enforcement["moderation"] {
		t.Fatalf("enforcement payload disagrees with the registry: %+v", enforcement)
	}

	var bounds []access.Boundary
	if err := json.Unmarshal([]byte(cfg.Bounds), &bounds); err != nil {
		t.Fatalf("bounds is not JSON: %v", err)
	}
	if len(bounds) != len(rules.Boundaries) {
		t.Fatalf("published %d boundaries, want %d", len(bounds), len(rules.Boundaries))
	}
}
