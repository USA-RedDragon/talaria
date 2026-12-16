package broker_test

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/host"
	"github.com/USA-RedDragon/talaria/internal/browser/nativemsg"
)

func TestPasskeyReverseRPC(t *testing.T) {
	t.Parallel()
	b, sock := start(t)
	called := map[string]json.RawMessage{}
	b.SetPasskeyHandler(func(_ context.Context, kind string, args json.RawMessage) (any, error) {
		called[kind] = args
		switch kind {
		case broker.KindPasskeyRequest:
			return map[string]any{"allow": true, "uv": false, "scope": "device", "approval_id": "n1"}, nil
		case broker.KindPasskeyUse:
			return map[string]any{"ok": true}, nil
		}
		return nil, &broker.Error{Op: "passkey", Code: broker.CodeRefused, Message: "unknown kind"}
	})
	conn := dialRaw(t, sock)
	for _, m := range []broker.Message{
		{Type: broker.TypeHostHello, ExtensionID: host.ExtensionID, HostPID: 1},
		{Type: broker.TypeHello, Version: extVersion},
	} {
		if err := nativemsg.Write(conn, mustJSON(t, m), nativemsg.MaxToBrowser); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := b.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	// A ceremony request is answered with the gate's decision.
	if err := nativemsg.Write(conn, mustJSON(t, broker.Message{Type: broker.TypePasskeyRequest, ID: pkID1,
		Args: json.RawMessage(`{"tab_id":3,"rp_id":"login.example.com","origin":"https://login.example.com"}`)}), nativemsg.MaxFromBrowser); err != nil {
		t.Fatal(err)
	}
	m := readBrokerFrame(t, conn, broker.TypePasskeyResult)
	if m.ID != pkID1 || !m.OK || m.Code != "" {
		t.Fatalf("result = %+v", m)
	}
	var d map[string]any
	if err := json.Unmarshal(m.Result, &d); err != nil || d["allow"] != true || d["approval_id"] != "n1" {
		t.Fatalf("result = %s (%v)", m.Result, err)
	}
	// A use report is acknowledged.
	if err := nativemsg.Write(conn, mustJSON(t, broker.Message{Type: broker.TypePasskeyUse, ID: pkID2,
		Args: json.RawMessage(`{"rp_id":"login.example.com","result":"ok"}`)}), nativemsg.MaxFromBrowser); err != nil {
		t.Fatal(err)
	}
	m = readBrokerFrame(t, conn, broker.TypePasskeyResult)
	if m.ID != pkID2 || !m.OK {
		t.Fatalf("use result = %+v", m)
	}
	if string(called[broker.KindPasskeyRequest]) == "" || string(called[broker.KindPasskeyUse]) == "" {
		t.Fatalf("handler calls = %v", called)
	}
}

const (
	pkID1 = "pk1"
	pkID2 = "pk2"
)

func TestPasskeyReverseRPCRefusedWithoutHandler(t *testing.T) {
	t.Parallel()
	b, sock := start(t)
	conn := dialRaw(t, sock)
	for _, m := range []broker.Message{
		{Type: broker.TypeHostHello, ExtensionID: host.ExtensionID, HostPID: 1},
		{Type: broker.TypeHello, Version: extVersion},
	} {
		if err := nativemsg.Write(conn, mustJSON(t, m), nativemsg.MaxToBrowser); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := b.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	if err := nativemsg.Write(conn, mustJSON(t, broker.Message{Type: broker.TypePasskeyRequest, ID: pkID1, Args: json.RawMessage(`{}`)}), nativemsg.MaxFromBrowser); err != nil {
		t.Fatal(err)
	}
	m := readBrokerFrame(t, conn, broker.TypePasskeyResult)
	if m.OK || m.Code != broker.CodeRefused || m.Error == "" {
		t.Fatalf("result = %+v", m)
	}
}

func TestPasskeyVaultReverseRPCAndSitesPush(t *testing.T) {
	t.Parallel()
	b, sock := start(t)
	b.SetVaultHandler(func(_ context.Context, args json.RawMessage) (any, error) {
		var a struct {
			Action string `json:"action"`
			Vault  string `json:"vault"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return nil, &broker.Error{Op: "passkey_vault", Code: broker.CodeRefused, Message: "bad arguments"}
		}
		if a.Action == "put" && a.Vault == "stale" {
			return nil, &broker.Error{Op: "passkey_vault", Code: "version_conflict", Message: "changed"}
		}
		return map[string]any{"version": 7, "vault": "blob"}, nil
	})
	conn := dialRaw(t, sock)
	for _, m := range []broker.Message{
		{Type: broker.TypeHostHello, ExtensionID: host.ExtensionID, HostPID: 1},
		{Type: broker.TypeHello, Version: extVersion},
	} {
		if err := nativemsg.Write(conn, mustJSON(t, m), nativemsg.MaxToBrowser); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := b.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	if err := nativemsg.Write(conn, mustJSON(t, broker.Message{Type: broker.TypePasskeyVault, ID: "v1",
		Args: json.RawMessage(`{"action":"get"}`)}), nativemsg.MaxFromBrowser); err != nil {
		t.Fatal(err)
	}
	m := readBrokerFrame(t, conn, broker.TypePasskeyResult)
	if m.ID != "v1" || !m.OK {
		t.Fatalf("vault get = %+v", m)
	}
	var d map[string]any
	if err := json.Unmarshal(m.Result, &d); err != nil || d["version"] != float64(7) || d["vault"] != "blob" {
		t.Fatalf("vault get = %s (%v)", m.Result, err)
	}
	if err := nativemsg.Write(conn, mustJSON(t, broker.Message{Type: broker.TypePasskeyVault, ID: "v2",
		Args: json.RawMessage(`{"action":"put","vault":"stale"}`)}), nativemsg.MaxFromBrowser); err != nil {
		t.Fatal(err)
	}
	m = readBrokerFrame(t, conn, broker.TypePasskeyResult)
	if m.OK || m.Code != "version_conflict" {
		t.Fatalf("vault put = %+v", m)
	}
	// Sites are pushed in the config message, and so is the loopback flag.
	b.SetPasskeySites([]broker.PasskeySite{{RpID: "login.example.com", Origin: "https://login.example.com"}})
	cfg := readBrokerFrame(t, conn, broker.TypeConfig)
	if len(cfg.PasskeySites) != 1 || cfg.PasskeySites[0].RpID != "login.example.com" {
		t.Fatalf("config sites = %+v", cfg.PasskeySites)
	}
	if cfg.PasskeyLoopback {
		t.Fatal("loopback is off in production config")
	}
	b.SetPasskeyLoopback(true)
	cfg = readBrokerFrame(t, conn, broker.TypeConfig)
	if !cfg.PasskeyLoopback {
		t.Fatal("the loopback flag was not pushed")
	}
}

// readBrokerFrame reads frames from the extension's connection until one of
// type arrives.
func readBrokerFrame(t *testing.T, conn net.Conn, typ string) broker.Message {
	t.Helper()
	for i := 0; i < 100; i++ {
		data, err := nativemsg.Read(conn, nativemsg.MaxToBrowser)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		var m broker.Message
		if err := json.Unmarshal(data, &m); err != nil {
			t.Fatalf("frame %s: %v", data, err)
		}
		if m.Type == typ {
			return m
		}
	}
	t.Fatalf("no %s frame arrived", typ)
	return broker.Message{}
}
