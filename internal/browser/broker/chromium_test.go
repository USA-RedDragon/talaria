package broker_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/host"
	"github.com/USA-RedDragon/talaria/internal/browser/nativemsg"
)

func sendFrame(t *testing.T, c net.Conn, m any) {
	t.Helper()
	if err := nativemsg.Write(c, mustJSON(t, m), nativemsg.MaxFromBrowser); err != nil {
		t.Fatal(err)
	}
}

func readFrame(t *testing.T, c net.Conn) broker.Message {
	t.Helper()
	data, err := nativemsg.Read(c, nativemsg.MaxToBrowser)
	if err != nil {
		t.Fatal(err)
	}
	var m broker.Message
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func diagnosticHost(t *testing.T, sock string) net.Conn {
	t.Helper()
	c := dialRaw(t, sock)
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	sendFrame(t, c, broker.Message{Type: broker.TypeHostHello, ExtensionID: broker.DiagnosticChromiumID, HostPID: 1})
	return c
}

func wantClosed(t *testing.T, c net.Conn) {
	t.Helper()
	if _, err := c.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("expected closed connection, got %v", err)
	}
}

const echoOp = "echo"
const featuresKey = "features"
const installationKey = "installation_id"
const engineKey = "engine"
const installation = "fd92fe23-a282-4f6c-8344-e4d36c3be108"

func diagnosticHello(id string) map[string]any {
	return map[string]any{typeKey: helloType, engineKey: chromiumEngine, installationKey: id, featuresKey: []string{"fixture_snapshot", "no_webRequestBlocking"}}
}

func TestDiagnosticConfig(t *testing.T) {
	t.Parallel()
	b, sock := start(t)
	b.SetAutologin([]string{"example.com"}, nil)
	b.SetDeviceID("firefox")
	ch := b.ForChromium()
	if ch == b || ch != b.ForChromium() {
		t.Fatal("expected a stable, separate endpoint")
	}
	c := diagnosticHost(t, sock)
	sendFrame(t, c, diagnosticHello(installation))
	if config := readFrame(t, c); config.Type != broker.TypeConfig || config.DeviceID != "" || config.HubURL != "" || len(config.AllowHosts)+len(config.AutologinHosts) != 0 {
		t.Fatalf("diagnostic config: %+v", config)
	}
	if hello, ok := ch.Connected(); !ok || hello.Engine != "chromium" || hello.InstallationID != installation || len(hello.Features) != 2 {
		t.Fatalf("status: %+v", hello)
	}
	if _, ok := b.Connected(); ok {
		t.Fatal("Chromium visible to default callers")
	}
}

func TestDiagnosticIdentity(t *testing.T) {
	t.Parallel()
	b, sock := start(t)
	ch := b.ForChromium()
	for _, bad := range []map[string]any{
		{engineKey: "firefox"}, {engineKey: ""}, {installationKey: ""}, {installationKey: "not-a-uuid"},
		{installationKey: "00000000-0000-0000-0000-000000000000"}, {featuresKey: nil},
		{featuresKey: []string{"fixture_snapshot"}}, {"extension_id": "other"},
	} {
		c := diagnosticHost(t, sock)
		hello := diagnosticHello(installation)
		for k, v := range bad {
			hello[k] = v
		}
		sendFrame(t, c, hello)
		wantClosed(t, c)
		if _, ok := ch.Connected(); ok {
			t.Fatalf("accepted invalid hello: %v", bad)
		}
	}
}

func connectDiagnostic(t *testing.T, sock string) net.Conn {
	t.Helper()
	c := diagnosticHost(t, sock)
	sendFrame(t, c, diagnosticHello(installation))
	if config := readFrame(t, c); config.Type != broker.TypeConfig {
		t.Fatalf("config = %+v", config)
	}
	return c
}

func TestIndependentEndpoints(t *testing.T) {
	t.Parallel()
	b, sock := start(t)
	ch := b.ForChromium()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	firefoxExit := connectHost(t, sock, host.ExtensionID)
	if _, err := b.WaitConnected(ctx); err != nil {
		t.Fatal(err)
	}
	changed := b.Changed()
	c := connectDiagnostic(t, sock)
	pending := make(chan error, 1)
	go func() { _, err := ch.Call(ctx, "snapshot", nil); pending <- err }()
	if m := readFrame(t, c); m.Op != "snapshot" {
		t.Fatalf("wrong request: %+v", m)
	}
	if raw, err := b.Call(ctx, "echo", 1); err != nil || string(raw) != "1" {
		t.Fatalf("Firefox call: %s, %v", raw, err)
	}
	other := diagnosticHost(t, sock)
	sendFrame(t, other, diagnosticHello("82e5c970-2dcf-45a0-b1f9-9d663f62ac21"))
	wantClosed(t, other)
	replacement := connectDiagnostic(t, sock)
	if m := readFrame(t, c); m.Type != broker.TypeReplaced {
		t.Fatalf("replacement: %+v", m)
	}
	if err := <-pending; !errors.Is(err, broker.ErrClosed) {
		t.Fatalf("pending call: %v", err)
	}
	// Close only once the broker is reading the replacement: connect() hands
	// the connection to its read loop after it has told the old one, and a
	// Windows AF_UNIX peer that closes before that first read can go
	// unnoticed until the listener closes. A served call proves the loop runs.
	echoed := make(chan error, 1)
	go func() { _, err := ch.Call(ctx, echoOp, 1); echoed <- err }()
	req := readFrame(t, replacement)
	if req.Op != echoOp {
		t.Fatalf("replacement request: %+v", req)
	}
	sendFrame(t, replacement, broker.Message{Type: broker.TypeResponse, ID: req.ID, OK: true})
	if err := <-echoed; err != nil {
		t.Fatalf("replacement call: %v", err)
	}
	gone := ch.Changed()
	_ = replacement.Close()
	select {
	case <-gone:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if _, err := ch.Call(ctx, "echo", 1); !errors.Is(err, broker.ErrNotConnected) {
		t.Fatalf("unexpected fallback: %v", err)
	}
	select {
	case err := <-firefoxExit:
		t.Fatalf("Firefox native host exited: %v", err)
	case <-changed:
		t.Fatal("Chromium affected Firefox connection")
	default:
	}
}

func TestDiagnosticShutdown(t *testing.T) {
	t.Parallel()
	b, sock, stop := startWithStop(t)
	ch := b.ForChromium()
	c := connectDiagnostic(t, sock)
	stop()
	if _, ok := ch.Connected(); ok {
		t.Fatal("endpoint outlived listener")
	}
	wantClosed(t, c)
}

func TestDiagnosticCannotUseFirefoxHost(t *testing.T) {
	t.Parallel()
	b, sock := start(t)
	ch := b.ForChromium()
	c := dialRaw(t, sock)
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	sendFrame(t, c, broker.Message{Type: broker.TypeHostHello, ExtensionID: host.ExtensionID, HostPID: 1})
	sendFrame(t, c, diagnosticHello(installation))
	wantClosed(t, c)
	if _, ok := b.Connected(); ok {
		t.Fatal("received Chromium hello on Firefox")
	}
	if _, ok := ch.Connected(); ok {
		t.Fatal("trusted extension instead of native host")
	}
}

func TestDiagnosticNotDefault(t *testing.T) {
	t.Parallel()
	_, sock := start(t)
	wantClosed(t, diagnosticHost(t, sock))
	if _, err := broker.Listen(broker.Options{Path: filepath.Join(filepath.Dir(sock), "other"), ExtensionID: broker.DiagnosticChromiumID}); err == nil {
		t.Fatal("diagnostic extension accepted as default")
	}
}
