package web_test

import (
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

const (
	pkuiHost   = "login.example.com"
	pkuiOrigin = "https://login.example.com"
)

// The passkey card and the Settings passkey list in the real page, as the
// approved mockup shows them: the choice, then the verify step (fresh or
// stale), Cancel, a verification that lapses before Approve, Deny, and the
// Revoke confirmation. testdata/passkeyui/run.js drives Chrome with the
// shared cdp.js; PASSKEYUI_SHOTS=dir saves <name>-<390|1280>-<light|dark>.png.
func TestPasskeyUIChrome(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	chrome := chromePath(t)
	e := setupComputers(t)
	e.svc.SetPasskeyGrants(e.opts.PasskeyGrants)
	msgs := []map[string]any{{kRole: roleUser, kText: "go"}, {kRole: roleAssistant, kText: textOnIt}}
	cmd := "browser_passkey"
	for i, id := range []string{"k1", "k2", "k3", "k4"} {
		e.gw.AddSession(&gatewaytest.Session{ID: id, Title: "Shot passkey " + id, Live: true, StartedAt: float64(900 - i), Messages: msgs,
			Prompts: []gateway.Prompt{{Kind: gateway.PromptApproval, PromptID: "p" + id, Command: &cmd,
				Choices:      []string{gateway.ChoiceOnce, gateway.ChoiceSession, gateway.ChoiceDevice, gateway.ChoiceDeny},
				PasskeyGrant: &gateway.PasskeyGrant{DeviceID: e.id, DeviceName: pcName, RpID: pkuiHost, RpName: "Example Login", Origin: pkuiOrigin, Account: pkAccount}}}})
	}
	e.plugin.SetPasskeyGrants(e.id, map[string]any{
		keyGrants: []any{
			map[string]any{keyRpID: pkuiHost, keyOrigin: pkuiOrigin, keyScope: pkScope, keyGrantedAt: 100, keyLastUsed: 0,
				keyApproval: "n1", keyAuthTime: 90, keyVerified: true},
			map[string]any{keyRpID: "id.example.org", keyOrigin: "https://id.example.org", keyScope: choiceSession, keyGrantedAt: 100,
				keySession: "k1", keyChatTitle: "Shot passkey k1", keyLastUsed: 0, keyApproval: "n2", keyAuthTime: 0, keyVerified: false},
		},
		"creds": []any{
			map[string]any{keyRpID: pkuiHost, keyOrigin: pkuiOrigin, "rp_name": "Example Login", keyAccount: pkAccount, "created": 5, "last_backup": 0, "sync": "synced", "last_sync": 9},
			map[string]any{keyRpID: "id.example.org", keyOrigin: "https://id.example.org", keyAccount: "Sam", "created": 6, "last_backup": 1700000100, "sync": "off", "last_sync": 0},
		},
		"audit": []any{map[string]any{keySite: "other.example.net", keyResult: "Permission granted", keyTime: 1700000000001, fieldAction: "Pre-approval"}, map[string]any{keySite: pkuiHost, keyResult: "Permission granted", "time": 1700000000000,
			fieldAction: "Pre-approval", keyScope: pkScope, "grant": "n1", keyAuthTime: 90}},
	})
	c := browserCmd(t.Context(), t, node, filepath.Join("testdata", "passkeyui", "run.js"), chrome, e.url, t.TempDir(), e.id)
	c.Env = append(os.Environ(), "PASSKEYUI_SHOTS="+os.Getenv("PASSKEYUI_SHOTS"))
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// Always without verification, Once from a verified card, and the
	// Deny that signs nothing: two grants reached the computer.
	got := make([]string, 0, len(e.plugin.PasskeyGrantTokens(e.id)))
	for _, tok := range e.plugin.PasskeyGrantTokens(e.id) {
		parts := strings.Split(strings.TrimPrefix(tok, "pk1."), ".")
		raw, err := base64.RawURLEncoding.DecodeString(parts[0])
		if err != nil {
			t.Fatal(err)
		}
		var c struct {
			Scope    string `json:"scope"`
			AuthTime int64  `json:"auth_time"`
		}
		if err := json.Unmarshal(raw, &c); err != nil {
			t.Fatal(err)
		}
		verified := "unverified"
		if c.AuthTime != 0 {
			verified = "verified"
		}
		got = append(got, c.Scope+" "+verified)
	}
	if want := "device unverified,once verified"; strings.Join(got, ",") != want {
		t.Fatalf("grants signed = %v, want %s", got, want)
	}
	if got := e.plugin.OpenedPasskeyWindows(e.id); strings.Join(got, ",") != pkuiHost+" backups,"+pkuiHost+" delete" {
		t.Fatalf("windows opened = %v", got)
	}
	if rev := e.plugin.RevokedPasskeyGrants(e.id); len(rev) != 1 || rev[0] != pkuiHost {
		t.Fatalf("revoked = %v", rev)
	}
}
