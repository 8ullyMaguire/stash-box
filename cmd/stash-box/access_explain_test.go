package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/service/access"
)

func TestAccessExplainDoesNotRewriteTheConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "explain.yml")
	body := "instance_id: read-only-id\nage_gate: none\n"
	if err := os.WriteFile(path, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// Make a rewrite detectable even on filesystems with coarse mtime resolution.
	if err := os.Chtimes(path, time.Unix(1000000000, 0), time.Unix(1000000000, 0)); err != nil {
		t.Fatal(err)
	}
	if err := initAccessExplainConfig(path); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(time.Unix(1000000000, 0)) {
		t.Fatalf("explain rewrote the config: mtime %v, was %v", after.ModTime(), before.ModTime())
	}
	if config.GetInstanceID() != "read-only-id" {
		t.Fatalf("config did not load: instance_id = %q", config.GetInstanceID())
	}
}

func TestAccessExplainDryRunUsesCandidateTier(t *testing.T) {
	old := *config.C
	oldTiers := append([]config.AccessTierConfig(nil), config.C.AccessTiers...)
	defer func() { *config.C = old; config.C.AccessTiers = oldTiers }()

	rows := append(append([]config.AccessTierConfig{}, oldTiers...), oldTiers[0])
	rows[3].Name = "seed"
	rows[3].UpAt = 1000
	rows[3].DownAt = 900
	config.C.AccessTiers = rows

	var buf bytes.Buffer
	if err := writeAccessExplain(&buf, explainInput{
		InstanceID:  "chooser-id",
		Rules:       access.CurrentRules(),
		Current:     0,
		MAU:         250,
		Enforcement: access.CurrentEnforcement(),
	}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"instance_id: chooser-id",
		"activity_signal: writes",
		"window_days: 30",
		"boundaries: 50/40, 200/180, 1000/900",
		"current_tier: 0 (open)",
		"dry_run_mau: 250",
		"candidate_tier: 2 (trusted)",
		"enforced: anonymous_read, api_key_min_level, edit_min_level, guest_upload_quarantine, guest_writes, registration, upload_min_level, vote_min_level",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("explain output missing %q:\n%s", want, out)
		}
	}
}
