package api

import (
	"net/http"
	"testing"

	"github.com/stashapp/stash-box/internal/config"
)

func TestAgeCookieIsSignedAndOnlyConfirmsWithTheExpectedValue(t *testing.T) {
	old := *config.C
	defer func() { *config.C = old }()
	config.C.SessionStoreKey = "a-test-session-key"

	token := ageToken()
	if token == "" {
		t.Fatal("age token is empty")
	}
	req := &http.Request{Header: http.Header{}}
	req.Header.Set("Cookie", "sb_age="+token)
	if !ageConfirmed(req) {
		t.Fatal("the signed cookie did not confirm age")
	}

	req.Header.Set("Cookie", "sb_age=tampered")
	if ageConfirmed(req) {
		t.Fatal("a forged cookie confirmed age")
	}

	// A different session key must invalidate an older cookie: an operator rotating
	// secrets is not the same visitor who confirmed a month ago.
	config.C.SessionStoreKey = "another-session-key"
	req.Header.Set("Cookie", "sb_age="+token)
	if ageConfirmed(req) {
		t.Fatal("cookie survived a session-key rotation")
	}
}
