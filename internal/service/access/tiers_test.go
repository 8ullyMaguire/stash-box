package access

import "testing"

func TestCandidateTierUsesDifferentUpAndDownThresholds(t *testing.T) {
	b := []Boundary{{Up: 50, Down: 40}, {Up: 200, Down: 180}}
	cases := []struct{ cur, mau, want int }{
		{0, 49, 0}, {0, 50, 1}, {1, 199, 1}, {1, 200, 2},
		{2, 181, 2}, {2, 180, 1}, {1, 41, 1}, {1, 40, 0},
		{0, 250, 2}, {2, 0, 0},
	}
	for _, c := range cases {
		if got := CandidateTier(c.cur, c.mau, b); got != c.want {
			t.Errorf("CandidateTier(%d,%d) = %d, want %d", c.cur, c.mau, got, c.want)
		}
	}
}

func TestPoliciesPublishTheConfiguredLadder(t *testing.T) {
	rows := Policies()
	if len(rows) != 3 {
		t.Fatalf("len(Policies()) = %d, want 3", len(rows))
	}
	if !rows[0].GuestWrites || rows[1].GuestWrites || rows[2].GuestWrites {
		t.Fatal("default guest writes must exist in tier 0 only")
	}
	for i, p := range rows {
		if want := []string{"open", "accounted", "trusted"}[i]; p.Name != want {
			t.Errorf("tier %d name = %q, want %q", i, p.Name, want)
		}
		if !p.AnonymousRead {
			t.Errorf("tier %d closes anonymous read, which D2 forbids", i)
		}
	}
	if b := Boundaries(); len(b) != 2 || b[0].Up != 50 || b[1].Up != 200 {
		t.Fatalf("boundaries do not follow the tier list: %+v", b)
	}
}
