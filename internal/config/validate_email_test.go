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

func TestAccessDefaults(t *testing.T) {
	if GetPublicAccess() {
		t.Fatal("public_access must default false so an upgrade cannot silently open an instance")
	}
	a := GetAccessConfig()
	if !a.Enabled || a.ForcedTier != -1 || a.ActivitySignal != "writes" ||
		a.WindowDays != 30 || a.DwellDays != 7 {
		t.Fatalf("access defaults changed: %+v", a)
	}
	rows := GetAccessTiers()
	if len(rows) != 3 || rows[0].Name != "open" || rows[1].UpAt != 50 ||
		rows[1].DownAt != 40 || rows[2].UpAt != 200 || rows[2].DownAt != 180 {
		t.Fatalf("tier defaults changed: %+v", rows)
	}
}
