package config

import (
	"strings"
	"testing"
)

func TestMissingEmailSettingsRefusesActivationWithoutTransport(t *testing.T) {
	old := *C
	defer func() { *C = old }()

	C.RequireActivation = false
	C.EmailHost = ""
	if got := GetMissingEmailSettings(); len(got) != 0 {
		t.Fatalf("default (no email verification, no SMTP) must be valid: %v", got)
	}

	C.RequireActivation = true
	C.EmailHost = ""
	C.HostURL = "https://stashdb.example.test"
	joined := strings.Join(GetMissingEmailSettings(), ", ")
	for _, key := range []string{"EmailHost", "EmailFrom"} {
		if !strings.Contains(joined, key) {
			t.Errorf("missing settings %q does not name %q", joined, key)
		}
	}

	C.EmailHost = "smtp.example.test"
	C.EmailFrom = "noreply@example.test"
	if got := GetMissingEmailSettings(); len(got) != 0 {
		t.Fatalf("activation with SMTP must be valid: %v", got)
	}
}

func TestAccessTierDefaults(t *testing.T) {
	old := *C
	defer func() { *C = old }()

	if GetPublicAccess() {
		t.Fatal("public_access must default false so an upgrade cannot silently open an instance")
	}
	if GetAccessTier1At() != 50 || GetAccessTier2At() != 200 ||
		GetAccessTier1ExitAt() != 40 || GetAccessTier2ExitAt() != 180 ||
		GetAccessTierDwellDays() != 7 {
		t.Fatalf("tier defaults changed: %d/%d %d/%d dwell=%d",
			GetAccessTier1At(), GetAccessTier2At(), GetAccessTier1ExitAt(),
			GetAccessTier2ExitAt(), GetAccessTierDwellDays())
	}
}
