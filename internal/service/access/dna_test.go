package access

import (
	"testing"
	"time"

	"github.com/stashapp/stash-box/internal/config"
)

func TestDNAIsCanonicalOverUnchangedState(t *testing.T) {
	currentTier.Store(1)
	snapshot.Store(&State{
		Tier: 1, MAU: 37, Since: time.Unix(0, 0).UTC(), WindowDays: 30,
		Signal: "writes", Source: "computed",
	})
	svc := &Service{}
	a, b := svc.Fingerprint(), svc.Fingerprint()
	if a.Document != b.Document || a.Digest != b.Digest {
		t.Fatalf("unchanged state produced two documents: %q / %q", a.Document, b.Document)
	}
	if len(a.Digest) != 64 {
		t.Fatalf("digest is not hex sha256: %q", a.Digest)
	}
	if a.State.ActiveTier != "accounted" || a.State.MAU != 37 ||
		a.State.Signal != "writes" || len(a.State.Boundaries) != 2 {
		t.Fatalf("published state does not match the state row: %+v", a.State)
	}
	if !a.Enforcement.AnonymousRead || a.Enforcement.VoteMinLevel {
		t.Fatalf("enforcement block does not tell the truth: %+v", a.Enforcement)
	}
	if a.GeneratedAt.IsZero() {
		t.Fatal("generated_at was not served")
	}
}

func TestDNAIdentityIsStableWhilePostureChanges(t *testing.T) {
	old := *config.C
	defer func() { *config.C = old }()
	config.C.InstanceID = "chooser-id"

	snapshot.Store(&State{Tier: 1, MAU: 10, WindowDays: 30})
	first := (&Service{}).Fingerprint()
	snapshot.Store(&State{Tier: 1, MAU: 99, WindowDays: 30})
	second := (&Service{}).Fingerprint()

	if first.InstanceID != "chooser-id" || second.InstanceID != "chooser-id" {
		t.Fatalf("instance_id not published: %q / %q", first.InstanceID, second.InstanceID)
	}
	if first.Digest == second.Digest {
		t.Fatal("changing MAU did not change the posture digest")
	}
	if !contains(first.Document, "chooser-id") {
		t.Fatalf("instance_id missing from the canonical document: %q", first.Document)
	}
}

func TestDNAPublishesPinReason(t *testing.T) {
	old := *config.C
	defer func() { *config.C = old }()
	config.C.Access.ForcedTier = 1
	config.C.Access.ForcedTierReason = "incident-2026-11-28"
	config.C.Access.ForcedTierUntil = "2099-01-01T00:00:00Z"

	fp := (&Service{}).Fingerprint()
	if !contains(fp.Document, "incident-2026-11-28") {
		t.Fatalf("pin reason missing from DNA document: %q", fp.Document)
	}
}

func TestDNAChangesWhenPolicyChanges(t *testing.T) {
	old := *config.C
	defer func() { *config.C = old }()
	currentTier.Store(2)
	snapshot.Store(&State{Tier: 2, MAU: 210, Since: time.Unix(0, 0).UTC(), WindowDays: 30})

	config.C.AgeGate = "interstitial"
	first := (&Service{}).Fingerprint()
	config.C.AgeGate = "sign_in"
	second := (&Service{}).Fingerprint()
	if first.Digest == second.Digest {
		t.Fatal("changing age_gate did not change the digest")
	}
	if !contains(second.Document, "sign_in") {
		t.Fatalf("published document does not carry the configured mechanism: %q", second.Document)
	}
}
