package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/service/access"
)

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
		"enforced: anonymous_read, registration",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("explain output missing %q:\n%s", want, out)
		}
	}
}
