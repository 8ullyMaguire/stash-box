package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/service"
)

func TestDNAEndpointIsPublicAndPublishesThePolicyTable(t *testing.T) {
	old := *config.C
	defer func() { *config.C = old }()
	config.C.HostURL = "https://stashdb.example.test"

	// Fingerprint is a pure read of the in-memory state; no database is needed.
	fac := service.NewFactory(nil, nil)
	req := httptest.NewRequest(http.MethodGet, "/dna.json", nil)
	rec := httptest.NewRecorder()
	handleDNA(*fac)(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("content type = %q", rec.Header().Get("Content-Type"))
	}
	var body struct {
		Version int    `json:"version"`
		Digest  string `json:"digest"`
		State   struct {
			ActiveTier string `json:"active_tier"`
		} `json:"state"`
		Tiers []struct {
			Name          string `json:"name"`
			AnonymousRead bool   `json:"anonymous_read"`
			GuestWrites   bool   `json:"guest_writes"`
		} `json:"tiers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("bad JSON: %v (%s)", err, rec.Body.String())
	}
	if len(body.Digest) != 64 {
		t.Fatalf("digest = %q, want 64 hex chars", body.Digest)
	}
	if body.State.ActiveTier == "" || len(body.Tiers) != 3 {
		t.Fatalf("missing tier data: %+v", body)
	}
	for i, tier := range body.Tiers {
		if !tier.AnonymousRead {
			t.Errorf("tier %d closes anonymous read", i)
		}
		if tier.GuestWrites != (i == 0) {
			t.Errorf("tier %d guest_writes = %v, want %v", i, tier.GuestWrites, i == 0)
		}
	}
}
