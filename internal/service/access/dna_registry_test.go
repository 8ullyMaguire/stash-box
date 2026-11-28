package access

import (
	"testing"

	"github.com/stashapp/stash-box/internal/gates"
)

func TestDNAEnforcementComesFromTheRegistry(t *testing.T) {
	e := CurrentEnforcement()
	if !e.AnonymousRead || !e.Registration {
		t.Fatalf("implemented gates missing from enforcement: %+v", e)
	}
	if e.VoteMinLevel || e.GuestWrites || e.Moderation {
		t.Fatalf("planned gates claimed as enforced: %+v", e)
	}

	old := gates.Snapshot()
	defer func() {
		for name, gate := range old {
			gates.SetEnforced(name, gate.Enforced)
		}
	}()
	gates.SetEnforced("vote_min_level", true)
	if !CurrentEnforcement().VoteMinLevel {
		t.Fatal("DNA did not follow a registry change")
	}
	gates.SetEnforced("registration", false)
	if CurrentEnforcement().Registration {
		t.Fatal("DNA kept advertising a gate the registry removed")
	}
}
