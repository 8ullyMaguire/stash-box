package api

import (
	"encoding/json"
	"net/http"

	"github.com/stashapp/stash-box/internal/service"
)

// GET /dna.json is public and registered BEFORE the SPA catch-all. A reader who wants
// to choose between instances must not need an account to read the terms of entry.
func handleDNA(fac service.Factory) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		fp := fac.Access().Fingerprint()
		writeAppHeaders(w)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_ = json.NewEncoder(w).Encode(fp)
	}
}
