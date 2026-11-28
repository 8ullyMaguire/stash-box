package api

import (
	"testing"

	"github.com/stashapp/stash-box/internal/service/access"
)

// This test lives in api, not access: the gates are registered by the init of
// the packages that REFUSE requests (auth and api). A package-local access test
// would see the unregistered registry and prove nothing about production.
func TestCurrentEnforcementMatchesApprovedGates(t *testing.T) {
	got := access.CurrentEnforcement()
	required := map[string]bool{
		"anonymous_read":          got.AnonymousRead,
		"registration":            got.Registration,
		"guest_writes":            got.GuestWrites,
		"vote_min_level":          got.VoteMinLevel,
		"edit_min_level":          got.EditMinLevel,
		"upload_min_level":        got.UploadMinLevel,
		"api_key_min_level":       got.APIKeyMinLevel,
		"guest_upload_quarantine": got.GuestUploadQuarantine,
	}
	for name, value := range required {
		if !value {
			t.Errorf("%s is not enforced", name)
		}
	}
	if got.Moderation {
		t.Errorf("unbuilt moderation gate published as enforced: %+v", got)
	}
}
