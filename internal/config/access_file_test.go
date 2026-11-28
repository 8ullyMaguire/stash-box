package config

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestAccessPolicyIsFileBacked(t *testing.T) {
	old := *C
	oldTiers := append([]AccessTierConfig(nil), C.AccessTiers...)
	defer func() { *C = old; C.AccessTiers = oldTiers; viper.Reset() }()
	viper.Reset()
	viper.SetConfigType("yaml")
	doc := `
age_gate: none
access:
  window_days: 9
  activity_signal: signups
  forced_tier: 1
access_tiers:
  - name: only
    up_at: 0
    down_at: 0
    anonymous_read: true
    registration: open
    guest_writes: false
    vote_min_level: 0
    edit_min_level: 0
    upload_min_level: 0
    api_key_min_level: 0
    moderation: owner
    guest_upload_quarantine: false
`
	if err := viper.ReadConfig(bytes.NewBufferString(doc)); err != nil {
		t.Fatal(err)
	}
	if err := Initialize(); err != nil {
		t.Fatal(err)
	}
	if GetAgeGate() != "none" || GetAccessConfig().WindowDays != 9 ||
		GetAccessConfig().ForcedTier != 1 || len(GetAccessTiers()) != 1 ||
		GetAccessTiers()[0].Name != "only" {
		t.Fatalf("file values did not reach runtime: %+v %+v %q",
			GetAccessConfig(), GetAccessTiers(), GetAgeGate())
	}
}

func TestInitializeKeepsCompiledLadderWhenFileOmitsIt(t *testing.T) {
	old := *C
	oldTiers := append([]AccessTierConfig(nil), C.AccessTiers...)
	defer func() { *C = old; C.AccessTiers = oldTiers; viper.Reset() }()
	viper.Reset()
	viper.SetConfigType("yaml")
	if err := viper.ReadConfig(strings.NewReader("age_gate: none\n")); err != nil {
		t.Fatal(err)
	}
	if err := Initialize(); err != nil {
		t.Fatal(err)
	}
	got := GetAccessTiers()
	if len(got) != len(oldTiers) || got[0].Name != "open" {
		t.Fatalf("compiled ladder was lost: %+v", got)
	}
}

func TestInstanceIDIsFileBacked(t *testing.T) {
	old := *C
	defer func() { *C = old }()
	C.InstanceID = ""
	C.HostURL = "https://stable.example"
	if got := GetInstanceID(); got != "" {
		t.Fatalf("unset instance_id = %q, want empty (federation refuses to guess an identity)", got)
	}
	C.InstanceID = "chooser-id"
	if got := GetInstanceID(); got != "chooser-id" {
		t.Fatalf("configured instance_id = %q, want chooser-id", got)
	}
}

func TestPinRequiresAReason(t *testing.T) {
	old := *C
	defer func() { *C = old }()
	C.Access.ForcedTier = 1
	C.Access.ForcedTierReason = ""
	err := ValidateAccess()
	if err == nil || !strings.Contains(err.Error(), "forced_tier_reason") {
		t.Fatalf("pin without reason was not refused: %v", err)
	}
	C.Access.ForcedTierReason = "incident-2026-11-28"
	if err := ValidateAccess(); err != nil {
		t.Fatalf("valid pin refused: %v", err)
	}
}

func TestExpiredPinIsIgnored(t *testing.T) {
	old := *C
	defer func() { *C = old }()
	C.Access.ForcedTier = 1
	C.Access.ForcedTierReason = "incident"
	C.Access.ForcedTierUntil = "2020-01-01T00:00:00Z"
	if got := EffectiveForcedTier(time.Now()); got != -1 {
		t.Fatalf("expired pin = %d, want -1", got)
	}
	C.Access.ForcedTierUntil = "2099-01-01T00:00:00Z"
	if got := EffectiveForcedTier(time.Now()); got != 1 {
		t.Fatalf("live pin = %d, want 1", got)
	}
}

func TestAccessTypoIsRefusedAtLoad(t *testing.T) {
	old := *C
	oldTiers := append([]AccessTierConfig(nil), C.AccessTiers...)
	defer func() { *C = old; C.AccessTiers = oldTiers; viper.Reset() }()
	viper.Reset()
	viper.SetConfigType("yaml")
	if err := viper.ReadConfig(bytes.NewBufferString("access:\n  windowdays: 9\n")); err != nil {
		t.Fatal(err)
	}
	if err := Initialize(); err != nil {
		t.Fatal(err)
	}
	err := ValidateAccess()
	if err == nil || !strings.Contains(err.Error(), "access.windowdays") {
		t.Fatalf("typo was not refused with its own key: %v", err)
	}
}
