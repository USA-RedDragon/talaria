package grants_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/grants"
	"github.com/USA-RedDragon/talaria/internal/hubapi"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

const (
	pkDevice        = "d_pk"
	pkGet           = "get"
	pkPut           = "put"
	pkVault         = "vault"
	pkSignin        = "Sign-in"
	grantAdd        = "add"
	grantRevoke     = "revoke"
	kLoopHost       = "localhost"
	kPasskeyAccount = "account"
	kPasskeyCreds   = "creds"
	kPasskeyResult  = "result"
	kOrigin         = "origin"
	kActivity       = "activity"
	kArm            = "arm"
	kToken          = "token"
	kRpID           = "rp_id"
	kVersion        = "version"
	pkLoop          = "http://localhost:18731"
)

// newHubKey returns a fresh Ed25519 pair that plays the hub.
func newHubKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

// pkRig is a gate in front of a fake broker with a passkey store, a hub key
// that signs passkey grants, and the handlers a broker would register.
type pkRig struct {
	gate  *grants.Gate
	inner *fakeInner
	sites func() []broker.PasskeySite
	mu    sync.Mutex
	vault map[string]string // hub vault fixture: version -> blob
	vq    [][2]string
	// computers is the hub's list of computers with the vault.
	computers []hubapi.VaultComputer
	priv      ed25519.PrivateKey
	pub       ed25519.PublicKey
	now       time.Time
}

func newPkRig(t *testing.T, opts func(*grants.Options)) *pkRig {
	t.Helper()
	r := &pkRig{inner: &fakeInner{reply: map[string]string{}}, vault: map[string]string{}, now: time.Now()}
	r.pub, r.priv = newHubKey(t)
	r.sites = func() []broker.PasskeySite { return nil }
	dir := t.TempDir()
	store, err := grants.OpenPasskeyStore(filepath.Join(dir, grants.PasskeyFileName), func() time.Time { return r.now })
	if err != nil {
		t.Fatal(err)
	}
	o := grants.Options{
		Inner: r.inner, Store: mustStore(t), PasskeyStore: store,
		Keys: &grants.KeyCache{Now: func() time.Time { return r.now }, Fetch: func(context.Context) ([]ed25519.PublicKey, error) {
			return []ed25519.PublicKey{r.pub}, nil
		}},
		Identity: func(context.Context) (string, string, error) { return testUser, pkDevice, nil },
		Apply:    func(_ []string, _ map[string]string) {},
		ApplyPasskeySites: func(s []broker.PasskeySite) {
			r.mu.Lock()
			r.sites = func() []broker.PasskeySite { return s }
			r.mu.Unlock()
		},
		Vault: func(_ context.Context, action string, version int64, blob string) (hubapi.VaultReply, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.vq = append(r.vq, [2]string{action, blob})
			switch action {
			case "get":
				return hubapi.VaultReply{Version: int64(len(r.vault)), Vault: r.vault["v"], Computers: r.computers}, nil
			case "put":
				if version != int64(len(r.vault)) {
					return hubapi.VaultReply{}, grants.ErrVaultConflict
				}
				r.vault["v"] = blob
				return hubapi.VaultReply{Version: version + 1, Computers: r.computers}, nil
			}
			return hubapi.VaultReply{}, errors.New("bad action")
		},
		Now: func() time.Time { return r.now },
	}
	if opts != nil {
		opts(&o)
	}
	r.gate = grants.NewGate(o)
	return r
}

func (r *pkRig) token(t *testing.T, mod func(*passkeygrant.Claims)) string {
	t.Helper()
	c := passkeygrant.Claims{Sub: testUser, DeviceID: pkDevice, RpID: pkRp, Origin: pkOrigin,
		Scope: passkeygrant.ScopeDevice, SessionID: "s1", ChatTitle: pkChat, Via: pkVia,
		AuthTime: r.now.Add(-time.Minute).Unix(), IssuedAt: r.now.Unix(), Expires: r.now.Add(2 * time.Minute).Unix()}
	if mod != nil {
		mod(&c)
	}
	tok, err := passkeygrant.Sign(r.priv, c)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func (r *pkRig) op(t *testing.T, args map[string]any) (map[string]any, error) {
	t.Helper()
	res, err := r.gate.Call(t.Context(), grants.PasskeyOpName, args)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatalf("result %s: %v", res, err)
	}
	return out, nil
}

func (r *pkRig) add(t *testing.T, mod func(*passkeygrant.Claims)) map[string]any {
	t.Helper()
	out, err := r.op(t, map[string]any{kAction: grantAdd, kToken: r.token(t, mod)})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func (r *pkRig) request(t *testing.T, args map[string]any) (map[string]any, error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.gate.HandlePasskey(t.Context(), raw)
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(res)
	if err != nil {
		t.Fatalf("marshal the passkey_request result: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("passkey_request result %s: %v", out, err)
	}
	return m, nil
}

func TestPasskeyAddListStatusRevoke(t *testing.T) {
	t.Parallel()
	r := newPkRig(t, nil)
	added := r.add(t, nil)
	g, ok := added["grant"].(map[string]any)
	if !ok {
		t.Fatalf("add = %v", added)
	}
	if g[kRpID] != pkRp || g[kOrigin] != pkOrigin || g["scope"] != "device" {
		t.Fatalf("add = %v", added)
	}
	if g["approval_id"] == "" || g["verified"] != true {
		t.Fatalf("add = %v", added)
	}
	list, err := r.op(t, map[string]any{kAction: kList})
	if err != nil {
		t.Fatal(err)
	}
	gs, ok := list["grants"].([]any)
	if !ok || len(gs) != 1 {
		t.Fatalf("list = %v", list)
	}
	st, err := r.op(t, map[string]any{kAction: kStatus, kRpID: pkRp, kOrigin: pkOrigin, kSessions: []string{"s1"}})
	if err != nil {
		t.Fatal(err)
	}
	if st["grant"] == nil {
		t.Fatalf("status = %v", st)
	}
	// The push to the extension carries the site.
	if s := r.sites(); len(s) != 1 || s[0].RpID != pkRp || s[0].Origin != pkOrigin {
		t.Fatalf("pushed sites = %+v", s)
	}
	out, err := r.op(t, map[string]any{kAction: grantRevoke, kRpID: pkRp, kOrigin: pkOrigin})
	if err != nil {
		t.Fatal(err)
	}
	if out["revoked"] != true {
		t.Fatalf("revoke = %v", out)
	}
	if s := r.sites(); len(s) != 0 {
		t.Fatalf("sites after revoke = %+v", s)
	}
	if st, _ := r.op(t, map[string]any{kAction: kStatus, kRpID: pkRp, kOrigin: pkOrigin}); st["grant"] != nil {
		t.Fatalf("status after revoke = %v", st)
	}
}

func TestPasskeyAddRefusals(t *testing.T) {
	t.Parallel()
	r := newPkRig(t, nil)
	if _, err := r.op(t, map[string]any{kAction: grantAdd, kToken: "pk1.garbage"}); err == nil {
		t.Fatal("a malformed token was accepted")
	}
	if _, err := r.op(t, map[string]any{kAction: grantAdd, kToken: r.token(t, func(c *passkeygrant.Claims) { c.Sub = "someone-else" })}); err == nil {
		t.Fatal("another user's grant was accepted")
	}
	if _, err := r.op(t, map[string]any{kAction: grantAdd, kToken: r.token(t, func(c *passkeygrant.Claims) { c.DeviceID = "d_other" })}); err == nil {
		t.Fatal("another computer's grant was accepted")
	}
	tok := r.token(t, nil)
	if _, err := r.op(t, map[string]any{kAction: grantAdd, kToken: tok}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.op(t, map[string]any{kAction: grantAdd, kToken: tok}); err == nil {
		t.Fatal("a replayed token was accepted")
	}
}

func TestPasskeyRequestConsumeAndAudit(t *testing.T) {
	t.Parallel()
	r := newPkRig(t, nil)
	r.add(t, func(c *passkeygrant.Claims) { c.Scope = passkeygrant.ScopeOnce })
	out, err := r.request(t, map[string]any{kTab: 7, kRpID: pkRp, kOrigin: pkOrigin})
	if err != nil {
		t.Fatal(err)
	}
	if out["allow"] != true || out["uv"] != true || out["scope"] != "once" || out["approval_id"] == "" {
		t.Fatalf("request = %v", out)
	}
	// The once grant is gone: a second ceremony on the same tab is refused.
	out, err = r.request(t, map[string]any{kTab: 7, kRpID: pkRp, kOrigin: pkOrigin})
	if err != nil {
		t.Fatal(err)
	}
	if out["allow"] != false {
		t.Fatalf("second request = %v", out)
	}
	act, err := r.op(t, map[string]any{kAction: kActivity})
	if err != nil {
		t.Fatal(err)
	}
	recs, ok := act["audit"].([]any)
	if !ok || len(recs) == 0 {
		t.Fatalf("no audit records: %v", act)
	}
	first, ok := recs[0].(map[string]any)
	if !ok {
		t.Fatalf("audit[0] = %v", recs[0])
	}
	if first["site"] != pkRp || first[kPasskeyResult] != "refused: no approval" {
		t.Fatalf("refusal audit = %v", first)
	}
}

func TestPasskeyRequestScopesAndBinding(t *testing.T) {
	t.Parallel()
	r := newPkRig(t, nil)
	r.add(t, func(c *passkeygrant.Claims) { c.Scope, c.SessionID = passkeygrant.ScopeSession, "s_chat" })
	// Unbound tab: a session grant does not hold.
	out, _ := r.request(t, map[string]any{kTab: 3, kRpID: pkRp, kOrigin: pkOrigin})
	if out["allow"] != false {
		t.Fatalf("unbound tab used a session grant: %v", out)
	}
	// Arm the tab for the chat and ask again.
	if _, err := r.op(t, map[string]any{kAction: kArm, kTab: 3, kRpID: pkRp, kOrigin: pkOrigin,
		kSessions: []string{"s_chat"}}); err != nil {
		t.Fatal(err)
	}
	out, err := r.request(t, map[string]any{kTab: 3, kRpID: pkRp, kOrigin: pkOrigin})
	if err != nil {
		t.Fatal(err)
	}
	if out["allow"] != true || out["scope"] != "session" {
		t.Fatalf("bound tab = %v", out)
	}
	// The binding is single-use: the once-equivalent chat grant stays, but a
	// new tab needs its own arm.
	out, _ = r.request(t, map[string]any{kTab: 4, kRpID: pkRp, kOrigin: pkOrigin})
	if out["allow"] != false {
		t.Fatalf("another tab used the chat's grant: %v", out)
	}
}

func TestPasskeyRequestOriginChecks(t *testing.T) {
	t.Parallel()
	r := newPkRig(t, nil)
	r.add(t, nil)
	if _, err := r.request(t, map[string]any{kTab: 1, kRpID: pkRp, kOrigin: "https://other.example.com"}); err == nil {
		t.Fatal("an origin that is not the rp's site was allowed")
	}
	out, _ := r.request(t, map[string]any{kTab: 1, kRpID: "other.example.com", kOrigin: "https://other.example.com"})
	if out["allow"] != false {
		t.Fatalf("a site with no grant was allowed: %v", out)
	}
	if _, err := r.request(t, map[string]any{kTab: 1, kRpID: kLoopHost, kOrigin: pkLoop}); err == nil {
		t.Fatal("a loopback origin was allowed without the test flag")
	}
	loop := newPkRig(t, func(o *grants.Options) { o.PasskeyLoopback = true })
	tok, err := passkeygrant.Sign(loop.priv, passkeygrant.Claims{Sub: testUser, DeviceID: pkDevice, RpID: kLoopHost,
		Origin: pkLoop, Scope: passkeygrant.ScopeDevice, Via: pkVia,
		AuthTime: loop.now.Add(-time.Minute).Unix(), IssuedAt: loop.now.Unix(), Expires: loop.now.Add(2 * time.Minute).Unix()},
		passkeygrant.AllowLoopbackOrigin())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := loop.op(t, map[string]any{kAction: grantAdd, kToken: tok}); err != nil {
		t.Fatal(err)
	}
	lout, err := loop.request(t, map[string]any{kTab: 1, kRpID: kLoopHost, kOrigin: pkLoop})
	if err != nil {
		t.Fatal(err)
	}
	if lout["allow"] != true {
		t.Fatalf("loopback request with the test flag = %v", out)
	}
}

func TestPasskeyUseAudit(t *testing.T) {
	t.Parallel()
	r := newPkRig(t, nil)
	r.add(t, nil)
	out, err := r.request(t, map[string]any{kTab: 9, kRpID: pkRp, kOrigin: pkOrigin})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.gate.PasskeyUse(t.Context(), map[string]any{kRpID: pkRp, kOrigin: pkOrigin,
		"approval_id": out["approval_id"], "scope": out["scope"], "auth_time": out["auth_time"],
		"uv": true, kPasskeyResult: "ok"}); err != nil {
		t.Fatal(err)
	}
	act, _ := r.op(t, map[string]any{kAction: kActivity})
	recs, ok := act["audit"].([]any)
	if !ok || len(recs) != 2 {
		t.Fatalf("audit = %v", act)
	}
	rec, ok := recs[0].(map[string]any)
	if !ok {
		t.Fatalf("audit[0] = %v", recs[0])
	}
	if rec[kPasskeyResult] != "ok" || rec["site"] != pkRp || rec["action"] != pkSignin || rec["mode"] != "pre-approved, unattended" {
		t.Fatalf("use audit = %v", rec)
	}
	if rec["grant"] == "" || rec["scope"] != "device" || rec["uv"] != true || rec["auth_time"] == float64(0) {
		t.Fatalf("use audit = %v", rec)
	}
	pre, ok := recs[1].(map[string]any)
	if !ok {
		t.Fatalf("audit[1] = %v", recs[1])
	}
	if pre[kPasskeyResult] != "Permission granted" || pre["action"] != "Pre-approval" {
		t.Fatalf("pre-approval audit = %v", pre)
	}
}

func TestVaultProxyPassesTheComputersThrough(t *testing.T) {
	t.Parallel()
	r := newPkRig(t, nil)
	r.computers = []hubapi.VaultComputer{
		{ID: "d_1", Name: "This <b>laptop</b>", SyncedAt: 1_800_000_000, This: true},
		{ID: "d_2", Name: "Framework laptop", SyncedAt: 1_799_999_000},
	}
	for _, a := range []string{pkGet, pkPut} {
		raw, err := json.Marshal(map[string]any{kAction: a, kVersion: len(r.vault), pkVault: "x"})
		if err != nil {
			t.Fatal(err)
		}
		out, err := r.gate.HandleVault(t.Context(), raw)
		if err != nil {
			t.Fatal(err)
		}
		m, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Computers []map[string]any `json:"computers"`
		}
		if err := json.Unmarshal(m, &got); err != nil {
			t.Fatalf("%s answer %s: %v", a, m, err)
		}
		if len(got.Computers) != 2 || got.Computers[0]["name"] != "This <b>laptop</b>" ||
			got.Computers[0]["this"] != true || got.Computers[1]["synced_at"] != float64(1_799_999_000) {
			t.Fatalf("%s computers = %s", a, m)
		}
	}
}

func TestVaultProxyGetPutAndConflict(t *testing.T) {
	t.Parallel()
	r := newPkRig(t, nil)
	raw, err := json.Marshal(map[string]any{kAction: pkGet})
	if err != nil {
		t.Fatal(err)
	}
	out, err := r.gate.HandleVault(t.Context(), raw)
	if err != nil {
		t.Fatal(err)
	}
	m, err := json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal the vault answer: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(m, &got); err != nil {
		t.Fatalf("vault answer %s: %v", m, err)
	}
	if got[kVersion] != float64(0) || got[pkVault] != "" {
		t.Fatalf("vault get = %v", got)
	}
	// A put with the right version goes through; the daemon never sees plaintext.
	put, err := json.Marshal(map[string]any{kAction: pkPut, kVersion: 0, pkVault: `{"v":1,"ct":"abc"}`})
	if err != nil {
		t.Fatal(err)
	}
	out, err = r.gate.HandleVault(t.Context(), put)
	if err != nil {
		t.Fatal(err)
	}
	m, err = json.Marshal(out)
	if err != nil {
		t.Fatalf("marshal the vault answer: %v", err)
	}
	if err := json.Unmarshal(m, &got); err != nil {
		t.Fatalf("vault answer %s: %v", m, err)
	}
	if got[kVersion] != float64(1) {
		t.Fatalf("vault put = %v", got)
	}
	// A stale version is refused with the hub's current version.
	stale, err := json.Marshal(map[string]any{kAction: pkPut, kVersion: 0, pkVault: `{"v":1,"ct":"xyz"}`})
	if err != nil {
		t.Fatal(err)
	}
	_, err = r.gate.HandleVault(t.Context(), stale)
	var be *broker.Error
	if !errors.As(err, &be) || be.Code != "version_conflict" {
		t.Fatalf("stale put: %v", err)
	}
	// An oversized blob is refused.
	big, err := json.Marshal(map[string]any{kAction: pkPut, kVersion: 1, pkVault: `{"v":1,"ct":"` + string(make([]byte, 300*1024)) + `"}`})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.gate.HandleVault(t.Context(), big); err == nil {
		t.Fatal("an oversized vault blob was accepted")
	}
}

const (
	kOpen   = "open"
	kWindow = "window"
)

func TestPasskeyCredsForwardsToExtension(t *testing.T) {
	t.Parallel()
	r := newPkRig(t, nil)
	r.inner.reply["passkey_creds"] = `{"creds":[{"rp_id":"login.example.com","origin":"https://login.example.com",` +
		`"account":"jacob","rp_name":"Example","created":1,"last_backup":0,"sync":"synced","last_sync":2,"staged":false}]}`
	out, err := r.op(t, map[string]any{kAction: kPasskeyCreds})
	if err != nil {
		t.Fatal(err)
	}
	creds, ok := out[kPasskeyCreds].([]any)
	if !ok || len(creds) != 1 {
		t.Fatalf("creds = %v", out)
	}
	c, _ := creds[0].(map[string]any)
	if c[kPasskeyAccount] != testUser || c["sync"] != "synced" || c["rp_name"] != "Example" {
		t.Fatalf("cred = %v", c)
	}
	// Only the listed metadata passes: a stray key field from the
	// extension never leaves the daemon.
	r.inner.reply["passkey_creds"] = `{"creds":[{"rp_id":"a.example","pkcs8":"SECRET","id":"cid"}]}`
	out, err = r.op(t, map[string]any{kAction: kPasskeyCreds})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "SECRET") || strings.Contains(string(raw), "cid") {
		t.Fatalf("creds leaked key material: %s", raw)
	}
}

func TestPasskeyOpenForwardsOnlyKnownWindows(t *testing.T) {
	t.Parallel()
	r := newPkRig(t, nil)
	r.inner.reply["passkey_open"] = `{"opened":true}`
	out, err := r.op(t, map[string]any{kAction: kOpen, kRpID: pkRp, kOrigin: pkOrigin, kWindow: "backups"})
	if err != nil {
		t.Fatal(err)
	}
	if out["opened"] != true {
		t.Fatalf("open = %v", out)
	}
	for _, bad := range []map[string]any{
		{kAction: kOpen, kRpID: pkRp, kOrigin: pkOrigin, kWindow: "eval"},
		{kAction: kOpen, kRpID: "other.example", kOrigin: pkOrigin, kWindow: "delete"},
		{kAction: kOpen, kRpID: pkRp, kOrigin: "http://" + pkRp, kWindow: "delete"},
	} {
		if _, err := r.op(t, bad); err == nil {
			t.Fatalf("open %v was not refused", bad)
		}
	}
	r.inner.mu.Lock()
	defer r.inner.mu.Unlock()
	n := 0
	for _, c := range r.inner.calls {
		if c == "passkey_open" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("passkey_open forwarded %d times, want 1", n)
	}
}

func TestPasskeyUseAuditCarriesAccount(t *testing.T) {
	t.Parallel()
	r := newPkRig(t, nil)
	if err := r.gate.PasskeyUse(t.Context(), map[string]any{kRpID: pkRp, kOrigin: pkOrigin,
		kPasskeyResult: "ok", kPasskeyAccount: testUser}); err != nil {
		t.Fatal(err)
	}
	act, _ := r.op(t, map[string]any{kAction: kActivity})
	recs, _ := act["audit"].([]any)
	rec, _ := recs[0].(map[string]any)
	if rec[kPasskeyAccount] != testUser {
		t.Fatalf("audit = %v", rec)
	}
}
