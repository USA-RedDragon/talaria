package broker_test

import (
	"context"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/host"
)

const (
	typeKey        = "type"
	helloType      = "hello"
	chromiumEngine = "chromium"
	extVersion     = "0.1.0"
	okHost         = "ok.test"
)

const ephemeralID = "abcdefghijklmnopabcdefghijklmnop"

type lookupFn = func(context.Context, string) ([]netip.Addr, error)

func startManaged(t *testing.T, lookup lookupFn) (*broker.Broker, net.Conn) {
	t.Helper()
	dir, err := os.MkdirTemp("", "hb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "state", broker.SocketName)
	b, err := broker.Listen(broker.Options{Path: sock, ExtensionID: ephemeralID, Lookup: lookup})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { _ = b.Serve(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	c := dialRaw(t, sock)
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	sendFrame(t, c, broker.Message{Type: broker.TypeHostHello, ExtensionID: ephemeralID, HostPID: 1})
	sendFrame(t, c, map[string]any{typeKey: helloType, engineKey: chromiumEngine, installationKey: installation})
	if m := readFrame(t, c); m.Type != broker.TypeConfig {
		t.Fatalf("config = %+v", m)
	}
	return b, c
}

func connectFirefoxRaw(t *testing.T, sock string) net.Conn {
	t.Helper()
	c := dialRaw(t, sock)
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	sendFrame(t, c, broker.Message{Type: broker.TypeHostHello, ExtensionID: host.ExtensionID, HostPID: 1})
	sendFrame(t, c, map[string]any{typeKey: helloType, "version": extVersion})
	if m := readFrame(t, c); m.Type != broker.TypeConfig {
		t.Fatalf("config = %+v", m)
	}
	if m := readFrame(t, c); m.Type != "auth_status" {
		t.Fatalf("legacy auth = %+v", m)
	}
	return c
}

func resolve(t *testing.T, c net.Conn, id, host string, ms int) {
	t.Helper()
	sendFrame(t, c, broker.Message{Type: broker.TypeDNSResolve, ID: id, Host: host, DeadlineMS: ms})
}

func TestManagedNeedsLookup(t *testing.T) {
	t.Parallel()
	p := filepath.Join(t.TempDir(), "s")
	if _, err := broker.Listen(broker.Options{Path: p, ExtensionID: ephemeralID}); err == nil {
		t.Fatal("managed id accepted without Lookup")
	}
	fn := func(context.Context, string) ([]netip.Addr, error) { return nil, nil }
	if _, err := broker.Listen(broker.Options{Path: p, ExtensionID: "browser@hermes-device", Lookup: fn}); err == nil {
		t.Fatal("Lookup accepted for the Firefox id")
	}
	if _, err := broker.Listen(broker.Options{Path: p, ExtensionID: broker.DiagnosticChromiumID, Lookup: fn}); err == nil {
		t.Fatal("diagnostic id accepted as managed")
	}
}

func TestDNSMultipleAnswers(t *testing.T) {
	t.Parallel()
	b, c := startManaged(t, func(_ context.Context, h string) ([]netip.Addr, error) {
		if h != "example.test" {
			t.Errorf("host %q", h)
		}
		return []netip.Addr{netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("::ffff:10.0.0.1"), netip.MustParseAddr("2001:db8::1")}, nil
	})
	if hello, ok := b.Connected(); !ok || hello.Engine != "chromium" {
		t.Fatalf("hello %+v %v", hello, ok)
	}
	resolve(t, c, "r-1", "example.test", 1000)
	m := readFrame(t, c)
	if m.Type != broker.TypeDNSResult || m.ID != "r-1" || !m.OK || len(m.Addrs) != 3 || m.Addrs[1] != "10.0.0.1" || m.Addrs[2] != "2001:db8::1" {
		t.Fatalf("answer %+v", m)
	}
}

func TestDNSFailClosed(t *testing.T) {
	t.Parallel()
	_, c := startManaged(t, func(_ context.Context, h string) ([]netip.Addr, error) {
		switch h {
		case "err.test":
			return []netip.Addr{netip.MustParseAddr("1.1.1.1")}, net.ErrClosed
		case "empty.test":
			return nil, nil
		case "invalid.test":
			return []netip.Addr{{}}, nil
		}
		return make([]netip.Addr, broker.MaxDNSAnswers+1), nil
	})
	for _, h := range []string{"err.test", "empty.test", "invalid.test", "many.test"} {
		resolve(t, c, "x", h, 1000)
		m := readFrame(t, c)
		if m.OK || len(m.Addrs) != 0 || m.Code != broker.CodeLookupFailed || m.ID != "x" {
			t.Fatalf("%s: %+v", h, m)
		}
	}
}

func TestDNSBadRequests(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	_, c := startManaged(t, func(context.Context, string) ([]netip.Addr, error) { calls.Add(1); return nil, nil })
	long := make([]byte, 254)
	for i := range long {
		long[i] = 'a'
	}
	for _, tc := range []struct {
		id, host string
		ms       int
	}{
		{"a", "", 100}, {"a", "1.2.3.4", 100}, {"a", "::1", 100}, {"a", "Example.com", 100}, {"a", "a b.com", 100},
		{"a", "a..com", 100}, {"a", string(long), 100}, {"a", okHost, 0}, {"a", okHost, -1}, {"a", okHost, 5001},
		{"bad id", okHost, 100}, {"", okHost, 100},
	} {
		resolve(t, c, tc.id, tc.host, tc.ms)
		m := readFrame(t, c)
		if m.OK || m.Code != broker.CodeBadRequest || len(m.Addrs) != 0 {
			t.Fatalf("%+v: %+v", tc, m)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("Lookup ran for a bad request")
	}
}

func TestDNSTimeoutIgnoringContext(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	_, c := startManaged(t, func(context.Context, string) ([]netip.Addr, error) {
		<-release // ignores ctx, then would answer
		return []netip.Addr{netip.MustParseAddr("1.1.1.1")}, nil
	})
	start := time.Now()
	resolve(t, c, "t", "slow.test", 50)
	m := readFrame(t, c)
	if m.OK || m.Code != broker.CodeDNSTimeout || len(m.Addrs) != 0 || time.Since(start) > 3*time.Second {
		t.Fatalf("%+v after %v", m, time.Since(start))
	}
}

func TestDNSRequestSpecificDeadline(t *testing.T) {
	t.Parallel()
	_, c := startManaged(t, func(ctx context.Context, h string) ([]netip.Addr, error) {
		if h == "fast.test" {
			return []netip.Addr{netip.MustParseAddr("1.1.1.1")}, nil
		}
		<-ctx.Done()
		return nil, ctx.Err()
	})
	resolve(t, c, "s", "slow.test", 30)
	resolve(t, c, "f", "fast.test", 4000)
	got := map[string]broker.Message{}
	for range 2 {
		m := readFrame(t, c)
		got[m.ID] = m
	}
	if got["s"].Code != broker.CodeDNSTimeout || !got["f"].OK {
		t.Fatalf("%+v", got)
	}
}

func TestDNSBoundedConcurrencyAndDuplicates(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var running, peak atomic.Int32
	_, c := startManaged(t, func(ctx context.Context, _ string) ([]netip.Addr, error) {
		n := running.Add(1)
		defer running.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
		return []netip.Addr{netip.MustParseAddr("1.1.1.1")}, nil
	})
	for _, id := range []string{"a", "b", "c", "d"} {
		resolve(t, c, id, "h.test", 4000)
	}
	// Wait until all four run, so the fifth and the duplicate hit the limit.
	deadline := time.Now().Add(5 * time.Second)
	for running.Load() < 4 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	resolve(t, c, "e", "h.test", 4000)
	if m := readFrame(t, c); m.ID != "e" || m.Code != broker.CodeBusy || m.OK {
		t.Fatalf("fifth: %+v", m)
	}
	resolve(t, c, "a", "h.test", 4000)
	if m := readFrame(t, c); m.ID != "a" || m.Code != broker.CodeBadRequest {
		t.Fatalf("duplicate: %+v", m)
	}
	close(release)
	for range 4 {
		if m := readFrame(t, c); !m.OK {
			t.Fatalf("answer: %+v", m)
		}
	}
	if peak.Load() > broker.MaxDNSConcurrent {
		t.Fatalf("peak %d", peak.Load())
	}
	resolve(t, c, "a", "h.test", 4000) // slot and id are free again
	if m := readFrame(t, c); !m.OK {
		t.Fatalf("reuse: %+v", m)
	}
}

func TestDNSDoesNotBlockCalls(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	b, c := startManaged(t, func(ctx context.Context, _ string) ([]netip.Addr, error) {
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, ctx.Err()
	})
	resolve(t, c, "p", "slow.test", 4000)
	errc := make(chan error, 1)
	go func() { _, err := b.Call(t.Context(), "echo", 1); errc <- err }()
	req := readFrame(t, c)
	if req.Op != "echo" {
		t.Fatalf("%+v", req)
	}
	sendFrame(t, c, broker.Message{Type: broker.TypeResponse, ID: req.ID, OK: true})
	if err := <-errc; err != nil {
		t.Fatal(err)
	}
}

func TestDNSCancelledOnDisconnect(t *testing.T) {
	t.Parallel()
	started, cancelled := make(chan struct{}), make(chan struct{})
	_, c := startManaged(t, func(ctx context.Context, _ string) ([]netip.Addr, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		return nil, ctx.Err()
	})
	resolve(t, c, "d", "slow.test", 5000)
	<-started
	_ = c.Close()
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("lookup outlived its connection")
	}
}

func TestDNSDisabledOnFirefoxEndpoint(t *testing.T) {
	t.Parallel()
	_, sock := start(t)
	c := connectFirefoxRaw(t, sock)
	resolve(t, c, "z", "example.test", 100)
	if m := readFrame(t, c); m.Type != broker.TypeDNSResult || m.OK || m.Code != broker.CodeDNSDisabled || len(m.Addrs) != 0 {
		t.Fatalf("%+v", m)
	}
}

func TestManagedRejectsBadHello(t *testing.T) {
	t.Parallel()
	dir, _ := os.MkdirTemp("", "hb")
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s", broker.SocketName)
	b, err := broker.Listen(broker.Options{Path: sock, ExtensionID: ephemeralID,
		Lookup: func(context.Context, string) ([]netip.Addr, error) { return nil, nil }})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = b.Serve(t.Context()) }()
	for _, hello := range []map[string]any{
		{"type": "hello"}, {typeKey: helloType, "engine": "firefox", installationKey: installation},
		{typeKey: helloType, engineKey: chromiumEngine, installationKey: "nope"}, {typeKey: helloType, engineKey: chromiumEngine, installationKey: installation, "extension_id": "other"},
	} {
		c := dialRaw(t, sock)
		_ = c.SetDeadline(time.Now().Add(5 * time.Second))
		sendFrame(t, c, broker.Message{Type: broker.TypeHostHello, ExtensionID: ephemeralID, HostPID: 1})
		sendFrame(t, c, hello)
		wantClosed(t, c)
	}
	c := dialRaw(t, sock) // another extension id is refused
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	sendFrame(t, c, broker.Message{Type: broker.TypeHostHello, ExtensionID: "pppppppppppppppppppppppppppppppp", HostPID: 1})
	wantClosed(t, c)
}

func TestDNSLeakedLookupsStayBounded(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var calls atomic.Int32
	_, c := startManaged(t, func(context.Context, string) ([]netip.Addr, error) {
		calls.Add(1)
		<-release // ignores ctx
		return []netip.Addr{netip.MustParseAddr("1.1.1.1")}, nil
	})
	for i := range broker.MaxDNSConcurrent {
		resolve(t, c, string(rune('a'+i)), "slow.test", 20)
		if m := readFrame(t, c); m.Code != broker.CodeDNSTimeout {
			t.Fatalf("%d: %+v", i, m)
		}
	}
	// Every Lookup is still running: new requests are refused, not started.
	for range 3 {
		resolve(t, c, "z", "slow.test", 20)
		if m := readFrame(t, c); m.Code != broker.CodeBusy || m.OK {
			t.Fatalf("leaked: %+v", m)
		}
	}
	if calls.Load() != broker.MaxDNSConcurrent {
		t.Fatalf("Lookup ran %d times", calls.Load())
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		resolve(t, c, "y", "slow.test", 1000)
		m := readFrame(t, c)
		if m.OK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slots never freed: %+v", m)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
