package access

import (
	"testing"

	"github.com/stashapp/stash-box/internal/config"
)

func TestCandidateTierWalksAnyNumberOfBoundaries(t *testing.T) {
	b := []Boundary{{Up: 50, Down: 40}, {Up: 200, Down: 180}, {Up: 1000, Down: 900}}
	cases := []struct{ cur, mau, want int }{
		{0, 49, 0}, {0, 50, 1}, {1, 199, 1}, {1, 200, 2},
		{2, 999, 2}, {2, 1000, 3}, {3, 901, 3}, {3, 900, 2},
		{3, 0, 0},
	}
	for _, c := range cases {
		if got := CandidateTier(c.cur, c.mau, b); got != c.want {
			t.Errorf("CandidateTier(%d,%d)=%d, want %d", c.cur, c.mau, got, c.want)
		}
	}
}

func TestRegistrationClosedIsTheLastConfiguredTier(t *testing.T) {
	old := *config.C
	oldTiers := append([]config.AccessTierConfig(nil), config.C.AccessTiers...)
	defer func() { *config.C = old; config.C.AccessTiers = oldTiers }()

	rows := config.GetAccessTiers()
	extra := rows[0]
	extra.Name = "seed"
	config.C.AccessTiers = append(append([]config.AccessTierConfig{}, rows...), extra)

	currentTier.Store(2)
	if RegistrationClosed() {
		t.Fatal("tier 2 of 4 must not close registration")
	}
	currentTier.Store(3)
	if !RegistrationClosed() {
		t.Fatal("the last configured tier must close registration")
	}
	currentTier.Store(0)
}

func TestMAUDefinitionsComeFromTheConfiguredSignal(t *testing.T) {
	for _, tc := range []struct{ signal, contains string }{
		{"writes", "edit_votes"},
		{"api_activity", "last_api_call"},
		{"signups", "created"},
	} {
		got := MAUDefinition(tc.signal, 30)
		if len(got) < 20 || !contains(got, tc.contains) {
			t.Errorf("definition for %q = %q, want it to mention %q", tc.signal, got, tc.contains)
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
