package access

import (
	"testing"
	"time"
)

func TestDNAIsCanonicalOverUnchangedState(t *testing.T) {
	currentTier.Store(1)
	snapshot.Store(&State{Tier: 1, MAU: 37, Since: time.Unix(0, 0).UTC(), WindowDays: 30})
	svc := &Service{}
	a, b := svc.Fingerprint(), svc.Fingerprint()
	if a.Document != b.Document || a.Digest != b.Digest {
		t.Fatalf("unchanged state produced two documents: %q / %q", a.Document, b.Document)
	}
	if len(a.Digest) != 64 {
		t.Fatalf("digest is not hex sha256: %q", a.Digest)
	}
	if a.State.ActiveTier != "accounted" || a.State.MAU != 37 {
		t.Fatalf("published state does not match the state row: %+v", a.State)
	}
	if a.GeneratedAt.IsZero() {
		t.Fatal("generated_at was not served")
	}
}

func TestDNAExposesGeneratedStateAndFullRestrictions(t *testing.T) {
	currentTier.Store(2)
	snapshot.Store(&State{Tier: 2, MAU: 210, Since: time.Unix(0, 0).UTC(), WindowDays: 30})
	fp := (&Service{}).Fingerprint()
	if len(fp.Tiers) != 3 {
		t.Fatalf("published %d tiers, want 3", len(fp.Tiers))
	}
	if fp.State.ActiveTier != "trusted" || fp.State.Thresholds.Up2 != 200 {
		t.Fatalf("published thresholds do not match config defaults: %+v", fp.State)
	}
}
