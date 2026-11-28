package gates

import "testing"

func TestRegistryStartsWithOnlyImplementedGates(t *testing.T) {
	snap := Snapshot()
	for name, want := range map[string]bool{
		"anonymous_read": true, "registration": true,
		"guest_writes": false, "vote_min_level": false, "edit_min_level": false,
		"upload_min_level": false, "api_key_min_level": false, "moderation": false,
		"guest_upload_quarantine": false,
	} {
		gate, ok := snap[name]
		if !ok {
			t.Fatalf("gate %q is missing from the registry", name)
		}
		if gate.Enforced != want {
			t.Errorf("gate %q enforced = %v, want %v", name, gate.Enforced, want)
		}
	}
}

func TestSetEnforcedIsVisibleInSnapshot(t *testing.T) {
	old := Snapshot()
	defer func() {
		for name, gate := range old {
			SetEnforced(name, gate.Enforced)
		}
	}()
	SetEnforced("vote_min_level", true)
	if !IsEnforced("vote_min_level") {
		t.Fatal("SetEnforced did not reach IsEnforced")
	}
	if !Snapshot()["vote_min_level"].Enforced {
		t.Fatal("SetEnforced did not reach Snapshot")
	}
}
