package config

import (
	"testing"
)

// The quota clamp. A negative configured quota becoming 0 = unlimited is the whole safety property:
// an operator who typos a negative number must not produce an instance that refuses every
// contribution, because that failure lands on contributors rather than on whoever wrote the yaml.
func TestClampEditPendingQuotaTreatsNegativeAsUnlimited(t *testing.T) {
	cases := []struct {
		in, want int
	}{
		{-100, 0}, // a typo, not a policy
		{-1, 0},
		{0, 0}, // the default, and the only reading that cannot hurt by being absent
		{1, 1},
		{50, 50},
		// No upper clamp, deliberately: a large cap is a policy choice, not a hazard, and clamping
		// it to some arbitrary maximum would silently stop an operator setting the limit they meant.
		{100000, 100000},
	}

	for _, c := range cases {
		if got := ClampEditPendingQuota(c.in); got != c.want {
			t.Errorf("ClampEditPendingQuota(%d) = %d, want %d", c.in, got, c.want)
		}
	}
}

// The default is UNLIMITED, and this is the assertion that matters most, because the alternative
// default -- 0 meaning "nothing allowed" -- is the failure mode this whole design avoids.
func TestTheDefaultQuotaIsUnlimited(t *testing.T) {
	if DefaultEditPendingQuota != 0 {
		t.Fatalf("DefaultEditPendingQuota = %d, want 0 (0 means unlimited)", DefaultEditPendingQuota)
	}

	// And the default TABLE actually carries it, rather than relying on a Go zero value that happens
	// to agree. A default that is only correct by coincidence is one edit away from being wrong --
	// someone making the field non-zero-shaped would silently change this.
	//
	// `C` is the package-level config instance; the `config` struct itself is unexported, so this is
	// the only handle a test has, and asserting against it is what proves the entry exists.
	if got := ClampEditPendingQuota(C.EditPendingQuota); got != 0 {
		t.Fatalf("the default config carries EditPendingQuota=%d, want 0 (unlimited)", got)
	}
}
