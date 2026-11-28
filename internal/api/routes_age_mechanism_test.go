package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gofrs/uuid"

	"github.com/stashapp/stash-box/internal/auth"
	"github.com/stashapp/stash-box/internal/config"
)

func TestAgeGateMechanisms(t *testing.T) {
	old := *config.C
	defer func() { *config.C = old }()
	config.C.SessionStoreKey = "test-key"

	nextCalled := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}
	call := func(mech string, ctx context.Context) *httptest.ResponseRecorder {
		config.C.AgeGate = mech
		req := httptest.NewRequest(http.MethodGet, "/performers", nil).WithContext(ctx)
		rec := httptest.NewRecorder()
		ageGate(nextCalled)(rec, req)
		return rec
	}

	if rec := call("none", context.Background()); rec.Code != http.StatusNoContent {
		t.Fatalf("none: status %d, want 204", rec.Code)
	}
	if rec := call("interstitial", context.Background()); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), "Adults only") {
		t.Fatalf("interstitial: %d %q", rec.Code, rec.Body.String())
	}
	if rec := call("sign_in", context.Background()); rec.Code != http.StatusSeeOther ||
		!strings.Contains(rec.Header().Get("Location"), "/login") {
		t.Fatalf("sign_in anonymous: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	user := &auth.AuthUser{ID: uuid.Must(uuid.NewV4())}
	ctx := context.WithValue(context.Background(), auth.ContextUser, user)
	if rec := call("sign_in", ctx); rec.Code != http.StatusNoContent {
		t.Fatalf("sign_in with user: %d, want 204", rec.Code)
	}
}
