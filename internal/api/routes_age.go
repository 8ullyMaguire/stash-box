package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"

	"github.com/stashapp/stash-box/internal/config"
)

// The age gate is a browser courtesy on the SPA, not an identity system: it stores no
// personal data and is signed with the existing session key. The GraphQL endpoint stays
// a machine surface; /dna.json publishes age_gate=required rather than claiming the API
// checks a cookie.
const ageCookie = "sb_age"

func ageToken() string {
	mac := hmac.New(sha256.New, config.GetSessionStoreKey())
	_, _ = mac.Write([]byte("stashbox-adult-confirmed-v1"))
	return hex.EncodeToString(mac.Sum(nil))
}

func ageConfirmed(r *http.Request) bool {
	c, err := r.Cookie(ageCookie)
	return err == nil && hmac.Equal([]byte(c.Value), []byte(ageToken()))
}

func confirmAge(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: ageCookie, Value: ageToken(), Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, MaxAge: 30 * 24 * 60 * 60,
	})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func ageGate(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if ageConfirmed(r) {
			next(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = fmt.Fprint(w, `<!doctype html><title>Age confirmation</title>`+
			`<h1>Adults only</h1><p>This catalogue contains adult material. Confirm you are of legal age.</p>`+
			`<form method="post" action="/age-confirm"><button type="submit">I am of legal age</button></form>`)
	}
}
