package grants_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/grants"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

const (
	pkSelectedAccount = "Synthetic account"
	kPasskeyGrantID   = "grant_id"
	kSelectable       = "selectable"
	pkArmSelected     = "arm_selected"
	pkTestHelper      = "helper"
	pkRevokeSelected  = "revoke_selected"
	pkSelectedChat    = "direct_chat"
	pkSelectedJob     = "scheduled_job"
)

func selectedPasskey(c *passkeygrant.Claims) {
	c.Scope, c.Via = passkeygrant.ScopeSelected, passkeygrant.ViaSettings
	c.SessionID, c.ChatTitle = "", ""
	c.Selection, c.Account = "v1."+strings.Repeat("A", 43), pkSelectedAccount
	c.Targets = []passkeygrant.Target{{Kind: passkeygrant.TargetChat, ID: pkSelectedChat, Name: "Fixture chat"},
		{Kind: passkeygrant.TargetJob, ID: pkSelectedJob, Name: "Fixture job", Schedule: "Every day"}}
}

func TestSelectedStoreKeepsLegacyRowsSeparate(t *testing.T) {
	t.Parallel()
	now := time.Now()
	path := filepath.Join(t.TempDir(), grants.PasskeyFileName)
	legacy := `{"grants":[{"rp_id":"login.example.com","origin":"https://login.example.com","approval_id":"fixture-legacy-id","scope":"device"}],"nonces":{}}`
	if err := os.WriteFile(path, []byte(legacy), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := grants.OpenPasskeyStore(path, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	old := s.Grants()
	if len(old) != 1 || old[0].Scope != passkeygrant.ScopeDevice {
		t.Fatal("old site permission failed to load")
	}
	first := passkeyClaims(now, selectedPasskey)
	added, err := s.Add(first)
	if err != nil {
		t.Fatal(err)
	}
	first.Targets[0].ID = "changed"
	if got := s.Grants(); len(got) != 2 || !slices.ContainsFunc(got, func(g grants.PasskeyGrant) bool {
		return g.Scope == passkeygrant.ScopeSelected && g.Account == pkSelectedAccount && g.Targets[0].ID == pkSelectedChat
	}) {
		t.Fatal("selected grant did not coexist with legacy grant or own its targets")
	}
	second := passkeyClaims(now, selectedPasskey)
	second.Nonce = passkeygrant.NewNonce()
	second.Selection = "v1." + strings.Repeat("B", 42) + "A"
	second.Account = "Second account"
	second.Targets = second.Targets[1:]
	another, err := s.Add(second)
	if err != nil {
		t.Fatal(err)
	}
	if added.GrantID == "" || another.GrantID == added.GrantID {
		t.Fatal("selected grants need distinct revoke handles")
	}

	assertLegacyPasskeyReader(t, path)
	reopened, err := grants.OpenPasskeyStore(path, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Grants(); len(got) != 3 || !slices.ContainsFunc(got, func(g grants.PasskeyGrant) bool {
		return g.GrantID == added.GrantID && g.Selection == first.Selection && g.Targets[0].ID == pkSelectedChat
	}) {
		t.Fatal("selected grant did not persist")
	}
	if _, err := reopened.Add(first); !errors.Is(err, grants.ErrNonceUsed) {
		t.Fatal("reloaded store accepted replay")
	}
	if ok, err := reopened.Revoke(pkRp, pkOrigin, "", ""); err != nil || !ok || len(reopened.Grants()) != 2 {
		t.Fatal("legacy revoke crossed into selected grants")
	}
	if _, ok, err := reopened.RevokeExact(pkRp, pkOrigin+":8443", added.GrantID); err != nil || ok {
		t.Fatal("different origin could revoke exact grant")
	}
	removed, ok, err := reopened.RevokeExact(pkRp, pkOrigin, added.GrantID)
	if err != nil || !ok || removed.GrantID != added.GrantID {
		t.Fatal("exact revoke failed")
	}
	if got := reopened.Grants(); len(got) != 1 || got[0].GrantID != another.GrantID {
		t.Fatal("exact revoke removed another grant")
	}
}

func assertLegacyPasskeyReader(t *testing.T, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var oldReader struct {
		Grants []struct {
			Scope string `json:"scope"`
		} `json:"grants"`
	}
	if err := json.Unmarshal(raw, &oldReader); err != nil || len(oldReader.Grants) != 1 || oldReader.Grants[0].Scope != passkeygrant.ScopeDevice {
		t.Fatal("an old daemon would read a new scope as a broad grant")
	}
}

func selectedCredFixture(t *testing.T, r *pkRig, c *passkeygrant.Claims) {
	t.Helper()
	creds, err := json.Marshal(map[string]any{kSelectable: true, "locked": false, kPasskeyCreds: []map[string]any{{
		"rp_id": c.RpID, "origin": c.Origin, "selection": c.Selection, kPasskeyAccount: c.Account,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	r.inner.reply["passkey_creds"] = string(creds)
}

func passkeyField[T any](t *testing.T, row map[string]any, key string) T {
	t.Helper()
	val, ok := row[key].(T)
	if !ok {
		t.Fatalf("missing or malformed %s", key)
	}
	return val
}

func addFixtureSelected(t *testing.T, r *pkRig, change func(*passkeygrant.Claims)) map[string]any {
	t.Helper()
	added := r.add(t, func(c *passkeygrant.Claims) {
		selectedPasskey(c)
		if change != nil {
			change(c)
		}
		selectedCredFixture(t, r, c)
	})
	return passkeyField[map[string]any](t, added, "grant")
}

func TestSelectedGateOnlyExactCallerAndArmedTab(t *testing.T) {
	t.Parallel()
	r := newPkRig(t, nil)
	added := addFixtureSelected(t, r, nil)
	site := map[string]any{kRpID: pkRp, kOrigin: pkOrigin}
	for _, tc := range []struct {
		name, direct, job string
		lineage           []string
		allow             bool
		checked           bool
	}{
		{name: "direct chat", direct: pkSelectedChat, lineage: []string{pkSelectedChat}, allow: true},
		{name: "named job", job: pkSelectedJob, checked: true, allow: true},
		{name: "unverified job", job: pkSelectedJob},
		{name: "unarmed"},
		{name: "legacy lineage", lineage: []string{pkSelectedChat}},
		{name: "helper inherits lineage", direct: pkTestHelper, lineage: []string{pkTestHelper, pkSelectedChat}},
		{name: "helper cannot name ancestor direct", direct: pkSelectedChat, lineage: []string{pkTestHelper, pkSelectedChat}},
		{name: "another job", job: "other_job"},
		{name: "mixed caller", job: pkSelectedJob, direct: pkSelectedChat},
	} {
		args := map[string]any{kAction: kStatus, kRpID: pkRp, kOrigin: pkOrigin,
			"direct_session_id": tc.direct, "job_id": tc.job, "job_checked": tc.checked, kSessions: tc.lineage}
		st, err := r.op(t, args)
		if err != nil || (st["grant"] != nil) != tc.allow {
			t.Errorf("%s: wrong status", tc.name)
		}
		args[kAction], args["tab_id"] = kArm, 53
		if _, err := r.op(t, args); err != nil {
			t.Fatalf("%s: arm: %v", tc.name, err)
		}
		req := map[string]any{kTab: 54, kRpID: site[kRpID], kOrigin: site[kOrigin], kSelectable: true}
		if out, err := r.request(t, req); err != nil || out["allow"] != false {
			t.Errorf("%s: another tab was allowed", tc.name)
		}
		req[kTab] = 53
		out, err := r.request(t, req)
		if err != nil || out["allow"] != tc.allow {
			t.Errorf("%s: selected authorization did not match status", tc.name)
		}
		if tc.allow && (out["scope"] != passkeygrant.ScopeSelected || out["selection"] != added["selection"]) {
			t.Errorf("%s: decision lacked the bound passkey", tc.name)
		}
		if out, err := r.request(t, req); err != nil || out["allow"] != false {
			t.Errorf("%s: reused armed tab", tc.name)
		}
	}
}

func TestSelectedGateNoLegacyFallback(t *testing.T) {
	t.Parallel()
	r := newPkRig(t, nil)
	r.add(t, nil)
	chosen := addFixtureSelected(t, r, nil)
	arm := map[string]any{kAction: pkArmSelected, kPasskeyGrantID: chosen[kPasskeyGrantID], kTab: 53, kRpID: pkRp, kOrigin: pkOrigin, "direct_session_id": pkSelectedChat}
	if out, err := r.op(t, arm); err != nil || out["armed"] != true {
		t.Fatal("could not arm selected caller")
	}
	req := map[string]any{kTab: 53, kRpID: pkRp, kOrigin: pkOrigin}
	if out, err := r.request(t, req); err != nil || out["allow"] != false {
		t.Fatal("old extension got legacy authorization for a selected binding")
	}
	if out, err := r.op(t, arm); err != nil || out["armed"] != true {
		t.Fatal("could not arm selected caller")
	}
	if out, err := r.op(t, map[string]any{kAction: pkRevokeSelected, kRpID: pkRp, kOrigin: pkOrigin, kPasskeyGrantID: chosen[kPasskeyGrantID]}); err != nil || out["revoked"] != true {
		t.Fatal("exact revoke failed")
	}
	req[kSelectable] = true
	if out, err := r.request(t, req); err != nil || out["allow"] != false {
		t.Fatal("revoked armed selection fell back to a legacy permission")
	}
	if out, err := r.op(t, arm); err != nil || out["armed"] != false {
		t.Fatal("arming a revoked selected permission succeeded")
	}
	list, err := r.op(t, map[string]any{kAction: kList})
	if err != nil || len(passkeyField[[]any](t, list, "grants")) != 1 {
		t.Fatal("exact revoke touched the legacy grant")
	}
	if out, err := r.request(t, req); err != nil || out["allow"] != true || out["scope"] != passkeygrant.ScopeDevice {
		t.Fatal("legacy unarmed authorization regressed")
	}
}

func TestSelectedGateCapabilityAndAudit(t *testing.T) {
	t.Parallel()
	r := newPkRig(t, nil)
	token := r.token(t, selectedPasskey)
	add := map[string]any{kAction: grantAdd, kToken: token}
	for _, fixture := range []string{
		`{"creds":[]}`,
		`{"selectable":true,"locked":true,"creds":[]}`,
		`{"selectable":true,"locked":false,"creds":[]}`,
	} {
		r.inner.reply["passkey_creds"] = fixture
		if _, err := r.op(t, add); err == nil {
			t.Fatal("stored selected permission without an eligible passkey")
		}
	}
	c := passkeyClaims(r.now, selectedPasskey)
	selectedCredFixture(t, r, c)
	out, err := r.op(t, map[string]any{kAction: kPasskeyCreds})
	if err != nil || out[kSelectable] != true || out["locked"] != false {
		t.Fatal("locked and selectable flags were not forwarded")
	}
	creds := passkeyField[[]any](t, out, kPasskeyCreds)
	if len(creds) != 1 {
		t.Fatal("credential metadata was not forwarded")
	}
	cred, ok := creds[0].(map[string]any)
	if !ok || cred["selection"] != c.Selection {
		t.Fatal("capability and eligible selector metadata were not forwarded")
	}
	added, err := r.op(t, add)
	if err != nil {
		t.Fatal(err)
	}
	id := passkeyField[map[string]any](t, added, "grant")[kPasskeyGrantID]
	if _, err := r.op(t, add); err == nil {
		t.Fatal("accepted replay of selected grant")
	}
	if out, err := r.op(t, map[string]any{kAction: pkRevokeSelected, kRpID: pkRp, kOrigin: pkOrigin, kPasskeyGrantID: id}); err != nil || out["revoked"] != true {
		t.Fatal("exact revoke failed")
	}
	if len(r.sites()) != 0 {
		t.Fatal("selected site was not removed from the extension config")
	}
	activity, err := r.op(t, map[string]any{kAction: kActivity})
	if err != nil {
		t.Fatal(err)
	}
	audit := passkeyField[[]any](t, activity, "audit")
	if len(audit) != 2 {
		t.Fatal("lifecycle audit missing")
	}
	for i, want := range []string{"Permission revoked", "Permission granted"} {
		event, ok := audit[i].(map[string]any)
		if !ok || event[kPasskeyResult] != want || event["action"] != "Settings" || event["scope"] != passkeygrant.ScopeSelected || event[kPasskeyAccount] != c.Account || event["user"] != c.Sub || len(passkeyField[[]any](t, event, "targets")) != 2 || event["selection"] != nil {
			t.Fatalf("event %d: incorrect approved metadata", i)
		}
	}
}

func TestSelectedUseAuditsOnlyConfirmedCeremony(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), grants.PasskeyFileName)
	var store *grants.PasskeyStore
	r := newPkRig(t, func(o *grants.Options) {
		var err error
		store, err = grants.OpenPasskeyStore(path, o.Now)
		if err != nil {
			t.Fatal(err)
		}
		o.PasskeyStore = store
	})
	row := addFixtureSelected(t, r, nil)
	report := map[string]any{kRpID: pkRp, kOrigin: pkOrigin, "scope": passkeygrant.ScopeSelected,
		"approval_id": row["approval_id"], kPasskeyAccount: "untrusted label", "uv": true, kPasskeyResult: "ok"}
	if err := r.gate.PasskeyUse(t.Context(), report); err == nil {
		t.Fatal("accepted a use report without a matching ceremony")
	}
	arm := map[string]any{kAction: kArm, kTab: 53, kRpID: pkRp, kOrigin: pkOrigin, "job_id": pkSelectedJob, "job_checked": true}
	req := map[string]any{kTab: 53, kRpID: pkRp, kOrigin: pkOrigin, kSelectable: true}
	for _, success := range []bool{false, true} {
		if out, err := r.op(t, arm); err != nil || out["armed"] != true {
			t.Fatal("could not arm selected passkey")
		}
		if out, err := r.request(t, req); err != nil || out["allow"] != true {
			t.Fatal("selected passkey was not authorized")
		}
		if store.Grants()[0].LastUsed != 0 {
			t.Fatal("authorization counted an assertion which had not signed")
		}
		report[kPasskeyResult] = "synthetic failure"
		if success {
			report[kPasskeyResult] = "ok"
		}
		if err := r.gate.PasskeyUse(t.Context(), report); err != nil {
			t.Fatal(err)
		}
		if err := r.gate.PasskeyUse(t.Context(), report); err == nil {
			t.Fatal("accepted a duplicate use report")
		}
		if (store.Grants()[0].LastUsed != 0) != success {
			t.Fatal("last used did not reflect a successful completed ceremony")
		}
	}
	reopened, err := grants.OpenPasskeyStore(path, func() time.Time { return r.now })
	if err != nil {
		t.Fatal(err)
	}
	audit := reopened.AuditLog()
	if len(audit) != 3 || audit[0].Result != "ok" || !audit[0].UP || !audit[0].UV ||
		audit[1].Result != "refused: selected passkey did not sign" || audit[1].UP || audit[1].UV {
		t.Fatal("durable use history did not reflect completed and refused ceremonies")
	}
	for _, event := range audit[:2] {
		if event.Account != pkSelectedAccount || len(event.Targets) != 2 || event.Action != "Scheduled job" {
			t.Fatal("use history did not use the signed account and target labels")
		}
	}
}
