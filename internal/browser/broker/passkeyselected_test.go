package broker_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/grants"
	"github.com/USA-RedDragon/talaria/internal/browser/host"
	"github.com/USA-RedDragon/talaria/internal/browser/nativemsg"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

const (
	wireRP      = "fixture.example.com"
	wireOrigin  = "https://fixture.example.com"
	wireChat    = "fixture_chat"
	wireAccount = "Fixture account"
)

func writeBrowserFrame(t *testing.T, conn net.Conn, payload broker.Message) {
	t.Helper()
	if err := nativemsg.Write(conn, mustJSON(t, payload), nativemsg.MaxFromBrowser); err != nil {
		t.Fatal(err)
	}
}

func newPasskeyBrowser(t *testing.T, sock string) net.Conn {
	t.Helper()
	conn := dialRaw(t, sock)
	if err := conn.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	writeBrowserFrame(t, conn, broker.Message{Type: broker.TypeHostHello, ExtensionID: host.ExtensionID, HostPID: 1})
	writeBrowserFrame(t, conn, broker.Message{Type: broker.TypeHello, Version: extVersion})
	readBrokerFrame(t, conn, broker.TypeConfig)
	return conn
}

func TestSelectedPasskeyDoesNotCrossExtensionReconnect(t *testing.T) {
	t.Parallel()
	b, sock := start(t)
	dir := t.TempDir()
	passkeys, err := grants.OpenPasskeyStore(filepath.Join(dir, grants.PasskeyFileName), nil)
	if err != nil {
		t.Fatal(err)
	}
	store, err := grants.OpenStore(filepath.Join(dir, grants.FileName), nil)
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	gate := grants.NewGate(grants.Options{Inner: b, Store: store, PasskeyStore: passkeys,
		Keys:       &grants.KeyCache{Fetch: func(context.Context) ([]ed25519.PublicKey, error) { return []ed25519.PublicKey{pub}, nil }},
		Identity:   func(context.Context) (string, string, error) { return "fixture", "d_fixture", nil },
		SetPasskey: b.SetPasskeyHandler, ApplyPasskeySites: b.SetPasskeySites})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	first := newPasskeyBrowser(t, sock)
	if _, err := b.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	selection := "v1." + strings.Repeat("A", 43)
	now := time.Now()
	claims := passkeygrant.Claims{Sub: "fixture", DeviceID: "d_fixture", RpID: wireRP, Origin: wireOrigin,
		Scope: passkeygrant.ScopeSelected, Via: passkeygrant.ViaSettings, Selection: selection, Account: wireAccount,
		Targets:  []passkeygrant.Target{{Kind: passkeygrant.TargetChat, ID: wireChat, Name: "Fixture chat"}},
		IssuedAt: now.Unix(), AuthTime: now.Unix(), Expires: now.Add(time.Minute).Unix()}
	token, err := passkeygrant.Sign(key, claims)
	if err != nil {
		t.Fatal(err)
	}
	add := make(chan error, 1)
	go func() {
		_, err := gate.Call(ctx, grants.PasskeyOpName, map[string]any{"action": "add", "token": token})
		add <- err
	}()
	fromGate := readBrokerFrame(t, first, broker.TypeRequest)
	if fromGate.Op != "passkey_creds" {
		t.Fatal("gate did not read back extension capabilities")
	}
	creds, err := json.Marshal(map[string]any{"selectable": true, "locked": false, "creds": []map[string]any{{
		"rp_id": wireRP, "origin": wireOrigin, "selection": selection, "account": wireAccount,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	writeBrowserFrame(t, first, broker.Message{Type: broker.TypeResponse, ID: fromGate.ID, OK: true, Result: creds})
	select {
	case err := <-add:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("daemon did not finish adding passkey")
	}
	cfg := readBrokerFrame(t, first, broker.TypeConfig)
	if len(cfg.PasskeySites) != 1 || cfg.PasskeySites[0].Origin != wireOrigin {
		t.Fatal("gate did not push the exact site")
	}
	arm := func() {
		t.Helper()
		raw, err := gate.Call(ctx, grants.PasskeyOpName, map[string]any{"action": "arm", "tab_id": 57, "rp_id": wireRP,
			"origin": wireOrigin, "direct_session_id": wireChat})
		var out struct {
			Armed bool `json:"armed"`
		}
		if err != nil || json.Unmarshal(raw, &out) != nil || !out.Armed {
			t.Fatal("daemon could not arm the fixture")
		}
	}
	request := func(c net.Conn, id string) grants.PasskeyDecision {
		t.Helper()
		raw, err := json.Marshal(grants.PasskeyRequest{TabID: 57, RpID: wireRP, Origin: wireOrigin, Selectable: true})
		if err != nil {
			t.Fatal(err)
		}
		writeBrowserFrame(t, c, broker.Message{Type: broker.TypePasskeyRequest, ID: id, Args: raw})
		result := readBrokerFrame(t, c, broker.TypePasskeyResult)
		var decision grants.PasskeyDecision
		if result.ID != id || !result.OK || json.Unmarshal(result.Result, &decision) != nil {
			t.Fatal("malformed fixture result")
		}
		return decision
	}
	arm()
	if ok := request(first, pkID1); !ok.Allow || ok.Selection != selection || ok.Scope != passkeygrant.ScopeSelected {
		t.Fatal("bound credential did not survive native RPC")
	}
	arm()
	second := newPasskeyBrowser(t, sock)
	readBrokerFrame(t, first, broker.TypeReplaced)
	if out := request(second, pkID2); out.Allow || out.Selection != "" {
		t.Fatal("replacement browser reused the old browser's armed tab")
	}
	arm()
	if ok := request(second, pkID1); !ok.Allow || ok.Selection != selection {
		t.Fatal("replacement browser could not use its own new arm")
	}
}
