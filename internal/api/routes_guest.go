package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/gates"
	"github.com/stashapp/stash-box/pkg/utils"
)

// A guest is a signed cookie, not a user row. It exists only to give a write a
// stable pseudonymous author while the active tier allows guest writes. It is
// refused on tampering just like sb_age, and it carries no claim of identity.
const guestCookie = "sb_guest"

func init() {
	gates.MarkEnforced("guest_writes", "api.server + edit.CreateVote")
}

func guestToken(id string) string {
	mac := hmac.New(sha256.New, config.GetSessionStoreKey())
	_, _ = mac.Write([]byte("stashbox-guest-v1:" + id))
	return id + "." + hex.EncodeToString(mac.Sum(nil))
}

func guestFromRequest(r *http.Request) (string, bool) {
	c, err := r.Cookie(guestCookie)
	if err != nil {
		return "", false
	}
	id, sig, ok := strings.Cut(c.Value, ".")
	if !ok || id == "" {
		return "", false
	}
	want := guestToken(id)
	gotSig := id + "." + sig
	if !hmac.Equal([]byte(gotSig), []byte(want)) {
		return "", false
	}
	return id, true
}

func mintGuest(w http.ResponseWriter, r *http.Request) {
	id, err := utils.GenerateRandomKey(16)
	if err != nil {
		http.Error(w, "cannot mint guest identity", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: guestCookie, Value: guestToken(id), Path: "/", HttpOnly: true,
		SameSite: http.SameSiteLaxMode, MaxAge: 30 * 24 * 60 * 60,
	})
	w.WriteHeader(http.StatusNoContent)
}
