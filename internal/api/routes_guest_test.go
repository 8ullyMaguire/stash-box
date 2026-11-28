package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestGuestCookieIsSignedAndTamperRefused(t *testing.T) {
	token := guestToken("visitor-1")
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "sb_guest", Value: token})
	id, ok := guestFromRequest(r)
	if !ok || id != "visitor-1" {
		t.Fatalf("valid guest cookie = %q, %v", id, ok)
	}

	tampered := httptest.NewRequest("GET", "/", nil)
	tampered.AddCookie(&http.Cookie{Name: "sb_guest", Value: token + "x"})
	id, ok = guestFromRequest(tampered)
	if ok || id != "" {
		t.Fatalf("tampered guest cookie was accepted as %q", id)
	}
}
