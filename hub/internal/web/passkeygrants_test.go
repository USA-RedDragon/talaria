package web_test

import (
	"net/http"
	"net/url"
	"testing"
)

const (
	keyTime      = "time"
	keySite      = "site"
	keyAccount   = "account"
	pkAccount    = "Jacob"
	keyRpID      = "rp_id"
	keyLastUsed  = "last_used"
	keyVerified  = "verified"
	keyGrantedAt = "granted_at"
	keyAuthTime  = "auth_time"
	keyOrigin    = "origin"
	keyGrants    = "grants"
	keyApproval  = "approval_id"
	keyChatTitle = "chat_title"
	keyResult    = "result"
	pkSite       = "login.example.com"
	pkOrigin     = "https://login.example.com"
	pkTitle      = "Pay"
	pkOK         = "ok"
	pkScope      = "device"
	pkVia        = "web"
)

// Settings lists what a computer allows with passkeys and takes a grant
// back; only the computer's owner may.
func TestPasskeyGrantsAPI(t *testing.T) {
	t.Parallel()
	e := setupComputers(t)
	c := client(t)
	m := login(t, e.hubEnv, c)
	e.plugin.SetPasskeyGrants(e.id, map[string]any{
		keyGrants: []any{map[string]any{keyRpID: pkSite, keyOrigin: pkOrigin,
			keyScope: pkScope, keyGrantedAt: 100, keySession: "s1", keyChatTitle: pkTitle, "via": pkVia,
			keyLastUsed: 0, keyApproval: "n1", keyAuthTime: 90, keyVerified: true}},
		"audit": []any{map[string]any{keySite: pkSite, keyResult: pkOK, keyTime: 1000,
			fieldAction: "Sign-in", "mode": "pre-approved, unattended"}},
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

// The card's "Sign in with Authentik" step asks the provider for a new
// sign-in (prompt=login), so a session the provider already holds cannot pass
// as a fresh verification. A plain login does not ask.
func TestFreshLoginAsksForANewSignIn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	noFollow := client(t)
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for next, want := range map[string]string{"/auth/login?fresh=1&next=/": "login", "/auth/login?next=/": ""} {
		resp, _ := get(t, noFollow, e.url+next)
		loc, err := url.Parse(resp.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		if got := loc.Query().Get("prompt"); got != want {
			t.Fatalf("%s: prompt = %q, want %q (%s)", next, got, want, loc)
		}
	}
}

// The Settings buttons Backups and Delete passkey ask the computer to open
// its own window; only the owner may, and only those two windows.
func TestPasskeyOpenWindowAPI(t *testing.T) {
	t.Parallel()
	e := setupComputers(t)
	c := client(t)
	m := login(t, e.hubEnv, c)
	url := e.url + "/api/computers/" + e.id + "/passkey-grants/login.example.com/open"
	body := map[string]any{keyOrigin: pkOrigin, "window": "delete"}
	if code, _, _ := call(t, c, http.MethodPost, url, "", body); code != http.StatusForbidden {
		t.Fatalf("open without CSRF = %d", code)
	}
	if code, out, text := call(t, c, http.MethodPost, url, m.CSRF, body); code != http.StatusOK || out["opened"] != true {
		t.Fatalf("open = %d %s", code, text)
	}
	if got := e.plugin.OpenedPasskeyWindows(e.id); len(got) != 1 || got[0] != pkSite+" delete" {
		t.Fatalf("plugin opened = %v", got)
	}
	if code, _, _ := call(t, c, http.MethodPost, url, m.CSRF, map[string]any{keyOrigin: pkOrigin, "window": "export"}); code != http.StatusBadRequest {
		t.Fatalf("a bad window = %d", code)
	}
	e.is.as("sub-bob", userBob)
	bob := client(t)
	bm := login(t, e.hubEnv, bob)
	if code, _, _ := call(t, bob, http.MethodPost, url, bm.CSRF, body); code != http.StatusNotFound {
		t.Fatalf("bob opens = %d", code)
	}
}
