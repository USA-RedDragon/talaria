package web_test

import (
	"net/http"
	"testing"
)

const (
	keyResult = "result"
	pkSite    = "login.example.com"
	pkOrigin  = "https://login.example.com"
	pkTitle   = "Pay"
	pkOK      = "ok"
	pkScope   = "device"
	pkVia     = "web"
)

// Settings lists what a computer allows with passkeys and takes a grant
// back; only the computer's owner may.
func TestPasskeyGrantsAPI(t *testing.T) {
	t.Parallel()
	e := setupComputers(t)
	c := client(t)
	m := login(t, e.hubEnv, c)
	e.plugin.SetPasskeyGrants(e.id, map[string]any{
		"grants": []any{map[string]any{"rp_id": pkSite, "origin": pkOrigin,
			"scope": pkScope, "granted_at": 100, keySession: "s1", "chat_title": pkTitle, "via": pkVia,
			"last_used": 0, "approval_id": "n1", "auth_time": 90, "verified": true}},
		"audit": []any{map[string]any{"site": pkSite, keyResult: pkOK, "time": 1000,
			"action": "Sign-in", "mode": "pre-approved, unattended"}},
	})
	base := e.url + "/api/computers/" + e.id + "/passkey-grants"
	var list struct {
		DeviceID string `json:"device_id"`
		Grants   []struct {
			RpID     string `json:"rp_id"`
			Origin   string `json:"origin"`
			Scope    string `json:"scope"`
			Verified bool   `json:"verified"`
		} `json:"grants"`
		Audit []struct {
			Site   string `json:"site"`
			Result string `json:"result"`
		} `json:"audit"`
	}
	if s := apiJSON(t, c, http.MethodGet, base, "", nil, &list); s != http.StatusOK || list.DeviceID != e.id ||
		len(list.Grants) != 1 || list.Grants[0].RpID != pkSite || list.Grants[0].Scope != pkScope ||
		!list.Grants[0].Verified || len(list.Audit) != 1 || list.Audit[0].Result != "ok" {
		t.Fatalf("list = %d %+v", s, list)
	}
	// Revoke needs the CSRF token and names the origin.
	if code, _, _ := call(t, c, http.MethodDelete, base+"/login.example.com", "", nil); code != http.StatusForbidden {
		t.Fatalf("revoke without CSRF = %d", code)
	}
	if code, body, text := call(t, c, http.MethodDelete, base+"/login.example.com?origin=https://login.example.com", m.CSRF, nil); code != http.StatusOK || body["revoked"] != true {
		t.Fatalf("revoke = %d %s", code, text)
	}
	if got := e.plugin.RevokedPasskeyGrants(e.id); len(got) != 1 || got[0] != pkSite {
		t.Fatalf("plugin revoked = %v", got)
	}
	// A bad site is refused, and another user gets no such computer.
	if code, _, _ := call(t, c, http.MethodDelete, base+"/not-a-host", m.CSRF, nil); code != http.StatusBadRequest {
		t.Fatalf("revoke of a bad site = %d", code)
	}
	e.is.as("sub-bob", userBob)
	bob := client(t)
	bm := login(t, e.hubEnv, bob)
	if code, _, _ := call(t, bob, http.MethodGet, base, "", nil); code != http.StatusNotFound {
		t.Fatalf("bob lists = %d", code)
	}
	if code, _, _ := call(t, bob, http.MethodDelete, base+"/login.example.com?origin=https://login.example.com", bm.CSRF, nil); code != http.StatusNotFound {
		t.Fatalf("bob revokes = %d", code)
	}
	// The verification endpoint tells the card how fresh the sign-in is.
	var v struct {
		SignedInAt int64 `json:"signed_in_at"`
		Fresh      bool  `json:"fresh"`
	}
	if s := apiJSON(t, c, http.MethodGet, e.url+"/api/passkey-verification", "", nil, &v); s != http.StatusOK {
		t.Fatalf("verification = %d", s)
	}
	if v.SignedInAt == 0 {
		t.Fatal("the sign-in time did not travel")
	}
}
