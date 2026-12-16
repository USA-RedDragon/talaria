package device_test

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

const (
	keyAudit    = "audit"
	keyRpID     = "rp_id"
	keyGrants   = "grants"
	keyOrigin   = "origin"
	keySite     = "site"
	keyAccount  = "account"
	fieldAction = "action"
	pkAccount   = "Jacob"
	pkDevice    = "device"
	// otherBackend is a backend the user has no computer on.
	otherBackend  = "elsewhere"
	passkeyRp     = "login.example.com"         //nolint:gosec // a test site name, not a credential
	passkeyOrigin = "https://login.example.com" //nolint:gosec // a test URL, not a credential
	pkTitle       = "Pay the bill"
)

// The hub signs the passkey grant with its device key for the computer, the
// user, the site and the chat, and the plugin gets it; the same key verifies
// it, and the approval's verification time travels with it.
func TestGrantPasskeySignsAndDelivers(t *testing.T) {
	t.Parallel()
	stores(t, func(t *testing.T, st *store.Store) {
		e := setup(t, st)
		ctx := context.Background()
		id := e.computer(deviceName)
		now := time.Now()
		req := hub.PasskeyGrantRequest{User: userAlice, BackendID: backendID, DeviceID: id,
			RpID: passkeyRp, Origin: passkeyOrigin, Scope: passkeygrant.ScopeDevice,
			SessionID: "s1", ChatTitle: pkTitle, Via: grantVia, AuthTime: now.Add(-time.Minute).Unix()}
		if err := e.a.dev.GrantPasskey(ctx, req); err != nil {
			t.Fatal(err)
		}
		toks := e.plugin.PasskeyGrantTokens(id)
		if len(toks) != 1 {
			t.Fatalf("tokens = %v", toks)
		}
		c, err := passkeygrant.Verify([]ed25519.PublicKey{pubKey(e.key)}, toks[0], time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if c.Sub != userAlice || c.DeviceID != id || c.RpID != passkeyRp || c.Origin != passkeyOrigin ||
			c.Scope != passkeygrant.ScopeDevice || c.SessionID != "s1" || c.ChatTitle != "Pay the bill" ||
			c.Via != grantVia || c.Expires-c.IssuedAt != int64((2*time.Minute).Seconds()) {
			t.Fatalf("claims = %+v", c)
		}
		if !passkeygrant.Verified(c) {
			t.Fatalf("the fresh approval is not verified: %+v", c)
		}
		// An unverified approval carries no auth time, so UV stays 0.
		unverified := req
		unverified.AuthTime = 0
		if err := e.a.dev.GrantPasskey(ctx, unverified); err != nil {
			t.Fatal(err)
		}
		toks = e.plugin.PasskeyGrantTokens(id)
		c, err = passkeygrant.Verify([]ed25519.PublicKey{pubKey(e.key)}, toks[1], time.Now())
		if err != nil || c.AuthTime != 0 || passkeygrant.Verified(c) {
			t.Fatalf("unverified claims = %+v %v", c, err)
		}
	})
}

// A computer that is not the answering user's, or a bad site, gets nothing
// signed.
func TestGrantPasskeyRefuses(t *testing.T) {
	t.Parallel()
	stores(t, func(t *testing.T, st *store.Store) {
		e := setup(t, st)
		ctx := context.Background()
		id := e.computer(deviceName)
		base := hub.PasskeyGrantRequest{User: userAlice, BackendID: backendID, DeviceID: id,
			RpID: passkeyRp, Origin: passkeyOrigin, Scope: passkeygrant.ScopeOnce, Via: grantVia}
		for name, req := range map[string]hub.PasskeyGrantRequest{
			"bob":           func() hub.PasskeyGrantRequest { r := base; r.User = userBob; return r }(),
			"sandbox":       func() hub.PasskeyGrantRequest { r := base; r.DeviceID = sandboxID; return r }(),
			"unknown":       func() hub.PasskeyGrantRequest { r := base; r.DeviceID = noDevice; return r }(),
			"other backend": func() hub.PasskeyGrantRequest { r := base; r.BackendID = otherBackend; return r }(),
		} {
			if err := e.a.dev.GrantPasskey(ctx, req); !errors.Is(err, hub.ErrUnknownDevice) {
				t.Errorf("%s: error = %v", name, err)
			}
		}
		bad := base
		bad.Origin = "http://login.example.com"
		if err := e.a.dev.GrantPasskey(ctx, bad); !errors.Is(err, hub.ErrBadValue) {
			t.Errorf("plain http origin: error = %v", err)
		}
		mismatch := base
		mismatch.RpID = "sso.example.com"
		if err := e.a.dev.GrantPasskey(ctx, mismatch); !errors.Is(err, hub.ErrBadValue) {
			t.Errorf("origin not the rp's site: error = %v", err)
		}
		if toks := e.plugin.PasskeyGrantTokens(id); len(toks) != 0 {
			t.Fatalf("refused requests reached the plugin: %v", toks)
		}
	})
}

// Plugin refusals become hub errors, and the lists and revokes reach the
// plugin.
func TestPasskeyGrantListAndRevoke(t *testing.T) {
	t.Parallel()
	stores(t, func(t *testing.T, st *store.Store) {
		e := setup(t, st)
		ctx := context.Background()
		id := e.computer(deviceName)
		e.plugin.SetPasskeyGrants(id, map[string]any{
			keyGrants: []any{map[string]any{keyRpID: passkeyRp, keyScope: pkDevice}},
			keyAudit:  []any{map[string]any{keySite: passkeyRp, keyResult: "ok"}},
		})
		list, err := e.a.dev.PasskeyGrants(ctx, userAlice, id)
		if err != nil || list.DeviceID != id || len(list.Grants) != 1 || list.Grants[0].RpID != passkeyRp ||
			len(list.Audit) != 1 || list.Audit[0].Result != "ok" {
			t.Fatalf("list = %+v %v", list, err)
		}
		ok, err := e.a.dev.RevokePasskeyGrant(ctx, userAlice, id, passkeyRp, passkeyOrigin)
		if err != nil || !ok {
			t.Fatalf("revoke = %v %v", ok, err)
		}
		if sites := e.plugin.RevokedPasskeyGrants(id); len(sites) != 1 || sites[0] != passkeyRp {
			t.Fatalf("revoked = %v", sites)
		}
		// Plugin refusals become hub errors, the same ones a sign-in
		// grant gets.
		e.plugin.RefusePasskeyGrants(http.StatusBadRequest, "refused")
		req := hub.PasskeyGrantRequest{User: userAlice, BackendID: backendID, DeviceID: id,
			RpID: passkeyRp, Origin: passkeyOrigin, Scope: passkeygrant.ScopeOnce, Via: "telegram"}
		if err := e.a.dev.GrantPasskey(ctx, req); !errors.Is(err, hub.ErrLoginGrantRefused) {
			t.Fatalf("refused = %v", err)
		}
		e.plugin.UnsupportedPasskeyGrants()
		if err := e.a.dev.GrantPasskey(ctx, req); !errors.Is(err, hub.ErrLoginGrantsUnsupported) {
			t.Fatalf("unsupported = %v", err)
		}
	})
}

// The list carries the extension's credential metadata, and the account a
// site sent at registration is joined to the grants and the activity of that
// site; opening a Backups or Delete window only asks the computer.
func TestPasskeyListCarriesAccountsAndOpensWindows(t *testing.T) {
	t.Parallel()
	stores(t, func(t *testing.T, st *store.Store) {
		e := setup(t, st)
		ctx := context.Background()
		id := e.computer(deviceName)
		e.plugin.SetPasskeyGrants(id, map[string]any{
			keyGrants: []any{map[string]any{keyRpID: passkeyRp, keyOrigin: passkeyOrigin, keyScope: pkDevice}},
			keyAudit:  []any{map[string]any{keySite: passkeyRp, keyResult: "ok"}, map[string]any{keySite: "other.example.org", keyResult: "ok"}},
			"creds": []any{map[string]any{keyRpID: passkeyRp, keyOrigin: passkeyOrigin, keyAccount: pkAccount, "created": 5,
				"last_backup": 0, "sync": "synced", "last_sync": 9}},
		})
		list, err := e.a.dev.PasskeyGrants(ctx, userAlice, id)
		if err != nil || len(list.Creds) != 1 || list.Creds[0].Account != pkAccount || list.Creds[0].Sync != "synced" ||
			list.Grants[0].Account != pkAccount || list.Audit[0].Account != pkAccount || list.Audit[1].Account != "" {
			t.Fatalf("list = %+v %v", list, err)
		}
		ok, err := e.a.dev.OpenPasskeyWindow(ctx, userAlice, id, passkeyRp, passkeyOrigin, "backups")
		if err != nil || !ok {
			t.Fatalf("open = %v %v", ok, err)
		}
		if got := e.plugin.OpenedPasskeyWindows(id); len(got) != 1 || got[0] != passkeyRp+" backups" {
			t.Fatalf("opened = %v", got)
		}
		if _, err := e.a.dev.OpenPasskeyWindow(ctx, userAlice, id, passkeyRp, passkeyOrigin, "export-keys"); !errors.Is(err, hub.ErrBadValue) {
			t.Fatalf("a bad window = %v", err)
		}
	})
}
