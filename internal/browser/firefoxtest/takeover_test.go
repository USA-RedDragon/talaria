//go:build unix

package firefoxtest_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/host"
	"github.com/USA-RedDragon/talaria/internal/browser/nativemsg"
)

// TestFirefoxStandby reproduces a test harness
// loading the extension as a temporary add-on while the user's installed
// extension is connected: the temporary one must stand by, never take the
// user's place, and get in by itself once the installed one is gone. Then
// another connection displaces it and it comes back on its own again.
func TestFirefoxStandby(t *testing.T) { //nolint:paralleltest // one Firefox at a time
	if os.Getenv("HERMES_BROWSER_E2E") != "1" {
		t.Skip("set HERMES_BROWSER_E2E=1 to drive a throwaway headless Firefox")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	logs := captureLogs(t)
	const installedVersion = "0.32.64"
	var installed *fakeConn
	var socket string
	b, _, _ := startFirefoxRig(ctx, t, nil, func(sock string) {
		socket = sock
		installed = dialFake(t, sock, map[string]any{hostType: "hello", "version": installedVersion,
			"build": "0123456789abcdef", "install_type": "normal"})
	})
	if h, _ := b.Connected(); h.Version != installedVersion {
		t.Fatalf("connected before Firefox = %+v", h)
	}

	// Either line: the broker took the temporary extension or kept it on standby.
	if !logs.wait(ctx, "msg=\"Browser extension ", "version="+e2eExtensionVersion) {
		t.Fatal("the temporary extension never tried to connect")
	}
	if h, _ := b.Connected(); h.Version != installedVersion || h.Dev {
		t.Fatalf("the temporary extension displaced the installed one: %+v", h)
	}
	if installed.replaced() {
		t.Fatal("the installed extension was told it was replaced")
	}

	installed.close()
	h := waitVersion(ctx, t, b, e2eExtensionVersion)
	if !h.Dev {
		t.Fatalf("the temporary extension is not marked as a development build: %+v", h)
	}
	t.Logf("standby extension got in: %+v", h)

	// Another development connection takes the place, as the newest one
	// does, then goes away: the displaced Firefox extension comes back by
	// itself instead of waiting for a click on its button.
	other := dialFake(t, socket, map[string]any{hostType: "hello", "version": "0.3.0", "install_type": "development"})
	waitVersion(ctx, t, b, "0.3.0")
	other.close()
	waitVersion(ctx, t, b, e2eExtensionVersion)
	var tabs json.RawMessage
	call(ctx, t, b, "tabs_list", map[string]any{}, &tabs)
}

func waitVersion(ctx context.Context, t *testing.T, b *broker.Broker, version string) broker.Hello {
	t.Helper()
	for {
		ch := b.Changed()
		if h, ok := b.Connected(); ok && h.Version == version {
			return h
		}
		select {
		case <-ch:
		case <-ctx.Done():
			h, _ := b.Connected()
			t.Fatalf("waiting for extension %s: connected is %+v", version, h)
		}
	}
}

// fakeConn is a native host connection the test plays itself.
type fakeConn struct {
	c    net.Conn
	mu   sync.Mutex
	seen []string
}

func dialFake(t *testing.T, sock string, hello map[string]any) *fakeConn {
	t.Helper()
	var d net.Dialer
	c, err := d.DialContext(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeConn{c: c}
	t.Cleanup(f.close)
	for _, m := range []any{broker.Message{Type: broker.TypeHostHello, ExtensionID: host.ExtensionID, HostPID: 1}, hello} {
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := nativemsg.Write(c, data, nativemsg.MaxFromBrowser); err != nil {
			t.Fatal(err)
		}
	}
	go func() {
		for {
			data, err := nativemsg.Read(c, nativemsg.MaxToBrowser)
			if err != nil {
				return
			}
			var m broker.Message
			_ = json.Unmarshal(data, &m)
			f.mu.Lock()
			f.seen = append(f.seen, m.Type)
			f.mu.Unlock()
		}
	}()
	return f
}

func (f *fakeConn) replaced() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.seen {
		if s == broker.TypeReplaced {
			return true
		}
	}
	return false
}

func (f *fakeConn) close() { _ = f.c.Close() }

// logRecorder keeps the broker's log lines, including debug ones.
type logRecorder struct {
	mu      sync.Mutex
	lines   []string
	changed chan struct{}
}

func captureLogs(t *testing.T) *logRecorder {
	t.Helper()
	r := &logRecorder{changed: make(chan struct{}, 1)}
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(r, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return r
}

func (r *logRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	r.lines = append(r.lines, string(p))
	r.mu.Unlock()
	select {
	case r.changed <- struct{}{}:
	default:
	}
	return len(p), nil
}

// wait reports whether a line with every part arrives before ctx ends.
func (r *logRecorder) wait(ctx context.Context, parts ...string) bool {
	for {
		r.mu.Lock()
		for _, l := range r.lines {
			ok := true
			for _, p := range parts {
				ok = ok && strings.Contains(l, p)
			}
			if ok {
				r.mu.Unlock()
				return true
			}
		}
		r.mu.Unlock()
		select {
		case <-r.changed:
		case <-ctx.Done():
			return false
		}
	}
}
