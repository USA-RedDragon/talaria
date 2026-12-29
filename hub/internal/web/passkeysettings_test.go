package web_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

const (
	passkeyGrantsPath = "/passkey-grants"
	keyPKSelectable   = "selectable"
	keyPKGrantID      = "grant_id"
	keyPKCreds        = "creds"
	pkChat            = "s1"
	pkOtherAccount    = "Example second account"
	pkSettingsGranted = "Permission granted"
	pkSettingsRevoked = "Permission revoked"
)

func syntheticPasskeySelection(repeat string) string {
	return "v1." + strings.Repeat(repeat, 43)
}

func passkeyListURL(e *computersEnv) string {
	return e.url + "/api/computers/" + e.id + passkeyGrantsPath
}

func selectedPasskeyForm(origin, selection string, refs ...hub.PasskeyTargetRef) hub.SelectedPasskeyRequest {
	return hub.SelectedPasskeyRequest{Origin: origin, Selection: selection, Targets: refs}
}

func savePasskeyFixture(t *testing.T, c *http.Client, e *computersEnv, csrf, selection, account string) hub.PasskeyGrant {
	t.Helper()
	r, text := post(t, c, passkeyListURL(e), csrf, e.url, selectedPasskeyForm(pkOrigin, selection,
		hub.PasskeyTargetRef{Kind: passkeygrant.TargetChat, ID: pkChat}))
	var out struct {
		Grant hub.PasskeyGrant `json:"grant"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil || r.StatusCode != http.StatusCreated {
		t.Fatalf("grant creation status = %d, want 201", r.StatusCode)
	}
	g := out.Grant
	if g.GrantID == "" || g.Selection != selection || g.Account != account || g.Scope != passkeygrant.ScopeSelected ||
		g.RpID != pkSite || g.Origin != pkOrigin || !g.Verified || g.Via != passkeygrant.ViaSettings || g.User != userAlice ||
		!slices.Equal(g.Targets, []passkeygrant.Target{{Kind: passkeygrant.TargetChat, ID: pkChat, Name: titleFirst}}) {
		t.Fatal("response was not the exact signed selected grant")
	}
	return g
}

func deletePasskeyFixture(t *testing.T, c *http.Client, u, csrf, origin string) (int, bool) {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodDelete, u, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("X-CSRF-Token", csrf)
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	resp, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Revoked bool `json:"revoked"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decode revoke response: %v", err)
	}
	return resp.StatusCode, out.Revoked
}

func TestSettingsPasskeyRevokeChecksThatOnlyTheExactGrantWasRemoved(t *testing.T) {
	t.Parallel()
	e := setupComputers(t)
	c := client(t)
	m := login(t, e.hubEnv, c)
	e.plugin.SetBinding(pkChat, e.id, homeAlice)
	first, second := syntheticPasskeySelection("A"), syntheticPasskeySelection("B")
	e.plugin.SetPasskeyGrants(e.id, map[string]any{
		keyPKSelectable: true,
		keyPKCreds: []hub.PasskeyCred{
			{RpID: pkSite, Origin: pkOrigin, Account: pkAccount, Selection: first},
			{RpID: pkSite, Origin: pkOrigin, Account: pkOtherAccount, Selection: second},
		},
		keyGrants: []any{hub.PasskeyGrant{Scope: pkScope, RpID: pkSite, Origin: pkOrigin}},
	})
	e.plugin.PersistSelectedPasskeyGrants()
	work := savePasskeyFixture(t, c, e, m.CSRF, first, pkAccount)
	other := savePasskeyFixture(t, c, e, m.CSRF, second, pkOtherAccount)
	query := url.Values{keyOrigin: {pkOrigin}, keyPKGrantID: {work.GrantID}}
	base := passkeyListURL(e)
	u := base + "/" + pkSite + "?" + query.Encode()
	e.plugin.PretendSelectedPasskeyRevoke(true)
	if code, ok := deletePasskeyFixture(t, c, u, m.CSRF, e.url); code != http.StatusBadGateway || ok {
		t.Fatalf("unconfirmed revoke = %d/%t, want 502/false", code, ok)
	}
	e.plugin.PretendSelectedPasskeyRevoke(false)
	if code, _ := deletePasskeyFixture(t, c, u, m.CSRF, ""); code != http.StatusForbidden {
		t.Fatalf("revoke without Origin = %d, want 403", code)
	}
	if code, _ := deletePasskeyFixture(t, c, u+"&grant_id=", m.CSRF, e.url); code != http.StatusBadRequest {
		t.Fatalf("revoke with duplicate grant ID = %d, want 400", code)
	}
	malformed := url.Values{keyOrigin: {pkOrigin}, "grant_id[]": {work.GrantID}}
	if code, _ := deletePasskeyFixture(t, c, base+"/"+pkSite+"?"+malformed.Encode(), m.CSRF, e.url); code != http.StatusBadRequest {
		t.Fatalf("revoke with a malformed selector = %d, want 400 without legacy fallback", code)
	}
	wrong := url.Values{keyOrigin: {pkOrigin + ":8443"}, keyPKGrantID: {work.GrantID}}
	if code, ok := deletePasskeyFixture(t, c, base+"/"+pkSite+"?"+wrong.Encode(), m.CSRF, e.url); code != http.StatusOK || ok {
		t.Fatalf("revoke with the wrong origin = %d/%t, want 200/false", code, ok)
	}
	if code, ok := deletePasskeyFixture(t, c, u, m.CSRF, e.url); code != http.StatusOK || !ok {
		t.Fatalf("exact revoke = %d/%t, want 200/true", code, ok)
	}
	if code, ok := deletePasskeyFixture(t, c, u, m.CSRF, e.url); code != http.StatusOK || ok {
		t.Fatalf("already revoked = %d/%t, want 200/false", code, ok)
	}
	var list hub.PasskeyGrantList
	if s := apiJSON(t, c, http.MethodGet, base, "", nil, &list); s != http.StatusOK || len(list.Grants) != 2 || len(list.Audit) != 3 {
		t.Fatalf("post-revoke read status/grants/audit = %d/%d/%d", s, len(list.Grants), len(list.Audit))
	}
	if !slices.ContainsFunc(list.Grants, func(g hub.PasskeyGrant) bool { return g.GrantID == other.GrantID && g.Account == pkOtherAccount }) ||
		!slices.ContainsFunc(list.Grants, func(g hub.PasskeyGrant) bool { return g.Scope == pkScope && g.Origin == pkOrigin && g.Account == "" }) {
		t.Fatal("exact revoke affected another permission or guessed the legacy permission's account")
	}
	assertSelectedPasskeyActivity(t, list.Audit, work)
	if len(e.plugin.RevokedPasskeyGrants(e.id)) != 0 {
		t.Fatal("exact revoke used the legacy plugin route")
	}
}

func assertSelectedPasskeyActivity(t *testing.T, activity []hub.PasskeyAudit, work hub.PasskeyGrant) {
	t.Helper()
	for _, result := range []string{pkSettingsGranted, pkSettingsRevoked} {
		if !slices.ContainsFunc(activity, func(a hub.PasskeyAudit) bool {
			return a.Grant == work.GrantID && a.User == userAlice && a.Account == pkAccount && a.Origin == pkOrigin &&
				a.Time > 0 && a.Scope == passkeygrant.ScopeSelected && a.Result == result && a.Action == "Settings" && slices.Equal(a.Targets, work.Targets)
		}) {
			t.Fatalf("missing exact activity for %s", result)
		}
	}
}

func TestSettingsPasskeyListIncludesOnlyConfirmedSelectionsAndBoundTargets(t *testing.T) {
	t.Parallel()
	e := setupComputers(t)
	c := client(t)
	_ = login(t, e.hubEnv, c)
	e.plugin.SetBinding(pkChat, e.id, homeAlice)
	first, second := syntheticPasskeySelection("A"), syntheticPasskeySelection("B")
	e.plugin.SetPasskeyGrants(e.id, map[string]any{
		keyPKSelectable: true,
		keyPKCreds: []hub.PasskeyCred{
			{RpID: pkSite, Origin: pkOrigin, Account: pkAccount, Selection: first},
			{RpID: pkSite, Origin: pkOrigin, Account: pkOtherAccount, Selection: second, Staged: true},
		},
	})
	var list struct {
		hub.PasskeyGrantList
		Targets []passkeygrant.Target `json:"targets"`
	}
	if s := apiJSON(t, c, http.MethodGet, passkeyListURL(e), "", nil, &list); s != http.StatusOK || !list.Selectable || list.Locked ||
		len(list.Creds) != 2 || list.Creds[0].Selection != first || list.Creds[1].Selection != "" ||
		!slices.Equal(list.Targets, []passkeygrant.Target{{Kind: passkeygrant.TargetChat, ID: pkChat, Name: titleFirst}}) {
		t.Fatalf("owner list did not expose the expected capability and target metadata (status %d)", s)
	}
}

func TestSettingsPasskeyTargetLookupFailureDoesNotHideOldGrants(t *testing.T) {
	t.Parallel()
	e := setupComputersWith(t, func(devices hub.Computers) hub.Computers {
		type listOnly = hub.Computers
		return struct{ listOnly }{devices}
	}, nil)
	c := client(t)
	m := login(t, e.hubEnv, c)
	selection := syntheticPasskeySelection("A")
	e.plugin.SetPasskeyGrants(e.id, map[string]any{
		keyPKSelectable: true,
		keyPKCreds:      []hub.PasskeyCred{{RpID: pkSite, Origin: pkOrigin, Account: pkAccount, Selection: selection}},
		keyGrants:       []hub.PasskeyGrant{{RpID: pkSite, Origin: pkOrigin, Scope: pkScope}},
	})
	base := passkeyListURL(e)
	var list struct {
		hub.PasskeyGrantList
		Targets            []passkeygrant.Target `json:"targets"`
		TargetsUnavailable bool                  `json:"targets_unavailable"`
	}
	if code := apiJSON(t, c, http.MethodGet, base, "", nil, &list); code != http.StatusOK || !list.TargetsUnavailable ||
		list.Targets == nil || len(list.Targets) != 0 || len(list.Grants) != 1 || list.Grants[0].Scope != pkScope {
		t.Fatalf("list did not preserve legacy permissions when target lookup failed (status %d)", code)
	}
	form := selectedPasskeyForm(pkOrigin, selection, hub.PasskeyTargetRef{Kind: passkeygrant.TargetChat, ID: pkChat})
	if r, _ := post(t, c, base, m.CSRF, e.url, form); r.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("save with failed target lookup = %d, want 503", r.StatusCode)
	}
	if n := len(e.plugin.PasskeyGrantTokens(e.id)); n != 0 {
		t.Fatalf("target lookup failure produced %d grants", n)
	}
}

func TestSettingsPasskeyRejectsUnownedDevicesAndInvalidSelections(t *testing.T) {
	t.Parallel()
	e := setupComputers(t)
	c := client(t)
	m := login(t, e.hubEnv, c)
	e.plugin.SetBinding(pkChat, e.id, homeAlice)
	selection := syntheticPasskeySelection("A")
	staged := syntheticPasskeySelection("B")
	creds := []hub.PasskeyCred{
		{RpID: pkSite, Origin: pkOrigin, Account: pkAccount, Selection: selection},
		{RpID: pkSite, Origin: pkOrigin, Account: pkOtherAccount, Selection: staged, Staged: true},
	}
	e.plugin.SetPasskeyGrants(e.id, map[string]any{keyPKSelectable: true, keyPKCreds: creds})
	base := passkeyListURL(e)
	ref := hub.PasskeyTargetRef{Kind: passkeygrant.TargetChat, ID: pkChat}
	for _, tc := range []struct {
		name string
		body any
		want int
	}{
		{"plain HTTP", selectedPasskeyForm("http://"+pkSite, selection, ref), http.StatusBadRequest},
		{"wildcard", selectedPasskeyForm("*.example.com", selection, ref), http.StatusBadRequest},
		{"invalid port", selectedPasskeyForm(pkOrigin+":65536", selection, ref), http.StatusBadRequest},
		{"userinfo", selectedPasskeyForm("https://example@"+pkSite, selection, ref), http.StatusBadRequest},
		{"loopback", selectedPasskeyForm("https://0x7f.0x1", selection, ref), http.StatusBadRequest},
		{"other origin port", selectedPasskeyForm(pkOrigin+":8443", selection, ref), http.StatusConflict},
		{"unknown selection", selectedPasskeyForm(pkOrigin, syntheticPasskeySelection("C"), ref), http.StatusConflict},
		{"staged", selectedPasskeyForm(pkOrigin, staged, ref), http.StatusConflict},
		{"empty targets", selectedPasskeyForm(pkOrigin, selection), http.StatusBadRequest},
		{"duplicate target", selectedPasskeyForm(pkOrigin, selection, ref, ref), http.StatusBadRequest},
		{"wrong kind", selectedPasskeyForm(pkOrigin, selection, hub.PasskeyTargetRef{Kind: passkeygrant.TargetJob, ID: pkChat}), http.StatusBadRequest},
		{"unbound chat", selectedPasskeyForm(pkOrigin, selection, hub.PasskeyTargetRef{Kind: passkeygrant.TargetChat, ID: "not-bound"}), http.StatusBadRequest},
		{"forged verification", struct {
			hub.SelectedPasskeyRequest
			Verified bool `json:"verified"`
		}{selectedPasskeyForm(pkOrigin, selection, ref), true}, http.StatusBadRequest},
	} {
		if r, _ := post(t, c, base, m.CSRF, e.url, tc.body); r.StatusCode != tc.want {
			t.Errorf("%s status = %d, want %d", tc.name, r.StatusCode, tc.want)
		}
	}
	form := selectedPasskeyForm(pkOrigin, selection, ref)
	for _, tc := range []struct {
		selectable, locked bool
		want               int
	}{
		{false, false, http.StatusNotImplemented},
		{true, true, http.StatusConflict},
	} {
		e.plugin.SetPasskeyGrants(e.id, map[string]any{keyPKSelectable: tc.selectable, "locked": tc.locked, keyPKCreds: creds})
		if r, _ := post(t, c, base, m.CSRF, e.url, form); r.StatusCode != tc.want {
			t.Errorf("capability/lock state status = %d, want %d", r.StatusCode, tc.want)
		}
	}
	e.is.as("sub-bob", userBob)
	bob := client(t)
	bm := login(t, e.hubEnv, bob)
	if r, _ := post(t, bob, base, bm.CSRF, e.url, form); r.StatusCode != http.StatusNotFound {
		t.Fatalf("grant on another owner's device = %d, want 404", r.StatusCode)
	}
	if n := len(e.plugin.PasskeyGrantTokens(e.id)); n != 0 {
		t.Fatalf("invalid settings requests produced %d grants", n)
	}
}

func TestSettingsPasskeyLocalFreshLoginShowsPasswordForm(t *testing.T) {
	t.Parallel()
	e := setupLocal(t)
	c := client(t)
	first := map[string]string{fieldName: nameAlice, fieldPassword: alicePhrase}
	if r, _ := post(t, c, e.url+"/auth/setup", "", e.url, first); r.StatusCode != http.StatusCreated {
		t.Fatalf("local setup status = %d", r.StatusCode)
	}
	before, _ := meOf(t, e, c)
	if r, _ := get(t, c, e.url+"/auth/login?fresh=1&next=/"); r.Request.URL.Path != "/login" ||
		r.Request.URL.Query().Get("fresh") != "1" || r.StatusCode != http.StatusOK {
		t.Fatalf("local fresh sign-in ended at %s with %d", r.Request.URL.Path, r.StatusCode)
	}
	if code := passwordLogin(t, e, c, userAlice, alicePhrase); code != http.StatusOK {
		t.Fatalf("local password reauthentication = %d", code)
	}
	after, _ := meOf(t, e, c)
	if after.User != userAlice || before.CSRF == "" || after.CSRF == "" || after.CSRF == before.CSRF {
		t.Fatal("reauthentication did not start a fresh local session")
	}
	var status struct {
		SettingsFresh bool `json:"settings_fresh"`
	}
	if code := apiJSON(t, c, http.MethodGet, e.url+"/api/passkey-verification", "", nil, &status); code != http.StatusOK || !status.SettingsFresh {
		t.Fatalf("local password verification status = %d/%t", code, status.SettingsFresh)
	}
}
