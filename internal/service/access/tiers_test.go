package access

import "testing"

func TestCandidateTierUsesDifferentUpAndDownThresholds(t *testing.T) {
	th := Thresholds{Up1: 50, Up2: 200, Down1: 40, Down2: 180, Dwell: 7}
	cases := []struct{ cur, mau, want int }{
		{0, 49, 0}, {0, 50, 1}, {1, 199, 1}, {1, 200, 2},
		{2, 181, 2}, {2, 180, 1}, {1, 41, 1}, {1, 40, 0},
		// A large upward jump selects the highest tier in one step; a large drop
		// walks both steps rather than sitting at tier 1 with zero writers.
		{0, 250, 2}, {2, 0, 0},
	}
	for _, c := range cases {
		if got := CandidateTier(c.cur, c.mau, th); got != c.want {
			t.Errorf("CandidateTier(%d,%d) = %d, want %d", c.cur, c.mau, got, c.want)
		}
	}
}

func TestPoliciesPublishTheSameLadderTheGatesRead(t *testing.T) {
	if len(Policies) != 3 {
		t.Fatalf("len(Policies) = %d, want 3", len(Policies))
	}
	if !Policies[0].GuestWrites || Policies[1].GuestWrites || Policies[2].GuestWrites {
		t.Fatal("guest writes must exist in tier 0 only")
	}
	for i, p := range Policies {
		if want := []string{"open", "accounted", "trusted"}[i]; p.Name != want {
			t.Errorf("tier %d name = %q, want %q", i, p.Name, want)
		}
		if want := []int{0, 50, 200}[i]; p.MinMAU != want {
			t.Errorf("tier %d mau_min = %d, want %d", i, p.MinMAU, want)
		}
		if !p.AnonymousRead {
			t.Errorf("tier %d closes anonymous read, which D2 forbids", i)
		}
	}
}
