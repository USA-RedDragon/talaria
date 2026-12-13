//go:build linux

package device_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/assertion"
	"github.com/USA-RedDragon/talaria/internal/device"
	"github.com/USA-RedDragon/talaria/internal/executor"
	"github.com/USA-RedDragon/talaria/internal/fstrack"
	"github.com/USA-RedDragon/talaria/internal/hubapi"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
)

// lateRelay plays the hub: it takes the daemon's exec leg with the device token and opens one to the plugin with
// a fresh hub assertion, then copies messages both ways.
type lateRelay struct {
	plugin string
	key    ed25519.PrivateKey
}

func (r lateRelay) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path != hubapi.PathExecLeg || req.Header.Get("Authorization") != "Bearer "+testToken {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	now := time.Now()
	tok, err := assertion.Sign(r.key, assertion.Claims{
		Aud: "alice", Leg: assertion.LegExec, Method: http.MethodGet, Path: protocol.PluginExecPath,
		Sub: "alice", DeviceID: "d_e2e", DeviceName: "e2e", IssuedAt: now.Unix(), Expires: now.Add(30 * time.Second).Unix(),
	})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	hdr := http.Header{}
	hdr.Set(assertion.Header, tok)
	ctx := req.Context()
	up, _, err := websocket.Dial(ctx, r.plugin+protocol.PluginExecPath, &websocket.DialOptions{HTTPHeader: hdr})
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer func() { _ = up.CloseNow() }()
	up.SetReadLimit(64 << 20)
	down, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	defer func() { _ = down.CloseNow() }()
	down.SetReadLimit(64 << 20)
	done := make(chan struct{}, 2)
	pump := func(src, dst *websocket.Conn) {
		defer func() { done <- struct{}{} }()
		for {
			typ, data, err := src.Read(ctx)
			if err != nil {
				_ = dst.Close(websocket.StatusGoingAway, "relay: other hop ended")
				return
			}
			if err := dst.Write(ctx, typ, data); err != nil {
				_ = src.Close(websocket.StatusGoingAway, "relay: other hop ended")
				return
			}
		}
	}
	go pump(down, up)
	go pump(up, down)
	<-done
}

// lateTracer is the file tracking service: it reports the path the job's start command made.
type lateTracer struct{ path string }

func (lateTracer) Watch(context.Context, string) (string, error) { return "w-late", nil }

func (l lateTracer) Finish(context.Context, string) (*fstrack.Report, error) {
	return &fstrack.Report{Mode: "lsm", Result: fstrack.Result{Created: []fstrack.Top{{Path: l.path, UID: uint32(os.Getuid())}}}}, nil //nolint:gosec // a uid
}

type lateOut struct {
	mu sync.Mutex
	sb strings.Builder
}

func (o *lateOut) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.sb.Write(p)
}

func (o *lateOut) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.sb.String()
}

// TestLateTraceReachesTheChatsLedger runs a background command through the real device protocol end to end
// (docs/protocol.md 4.12): the plugin's exec route and Hub start the command on a real daemon (device client,
// spool and executor, with a fake file tracking service), the command's scope still holds a process after the
// start command's exit, so the exit carries no trace, and when the job ends the daemon sends the trace after the
// exit. The recorder the plugin's spawn hook made, which runs on a thread of the exec leg, must write the traced
// path in the ledger of the chat that started the job (plugin/device/tests/test_late_trace_e2e.py). Without
// the context of the start (commit 1b3ddb85) the recorder cannot ask the device for the home folder and drops
// the path. It needs TALARIA_LATE_E2E=1 and hermes on PATH.
func TestLateTraceReachesTheChatsLedger(t *testing.T) { //nolint:paralleltest // one plugin server at a time
	if os.Getenv("TALARIA_LATE_E2E") != "1" {
		t.Skip("set TALARIA_LATE_E2E=1 to run the plugin's route against a real daemon")
	}
	if _, err := exec.LookPath("hermes"); err != nil {
		t.Skip("hermes is not on PATH; the plugin needs the Hermes runtime")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	root := filepath.Join(home, "work")
	for _, d := range []string{root, filepath.Join(home, ".cache"), filepath.Join(dir, "spool"), filepath.Join(dir, "bin")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	traced := filepath.Join(home, ".cache", "late-e2e-out")
	jobDone := filepath.Join(dir, "job-done")

	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	out := &lateOut{}
	py := exec.CommandContext(ctx, "sh", "scripts/test-plugin.sh",
		"-s", "plugin/device/tests", "-t", "plugin/device/tests", "-p", "test_late_trace_e2e.py", "-v")
	py.Dir = repo
	py.Env = append(os.Environ(), "HERMES_LATE_E2E_DIR="+dir, "HERMES_LATE_E2E_ROOT="+root,
		"HERMES_LATE_E2E_TRACED="+traced, "HERMES_LATE_E2E_KEY="+base64.StdEncoding.EncodeToString(pub))
	py.Stdout, py.Stderr = out, out
	if err := py.Start(); err != nil {
		t.Fatal(err)
	}
	pyDone := make(chan error, 1)
	go func() { pyDone <- py.Wait() }()
	waitFile := func(name string) string {
		t.Helper()
		for {
			if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
				return string(b)
			}
			select {
			case err := <-pyDone:
				t.Fatalf("plugin side ended while waiting for %s: %v\n%s", name, err, out)
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s\n%s", name, out)
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	port := strings.TrimSpace(waitFile("port"))

	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: lateRelay{plugin: "ws://127.0.0.1:" + port, key: key}, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	// systemd-run and systemctl that only run the command: a command with a scope of its own is traced.
	for name, body := range map[string]string{
		"systemd-run": "#!/bin/sh\nwhile [ \"$1\" != -- ]; do shift; done\nshift\nexec \"$@\"\n",
		"systemctl":   "#!/bin/sh\nexit 0\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, "bin", name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, "bin", name), 0o700); err != nil { //nolint:gosec // a script of this test
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	scope := &executor.Scope{SystemdRun: filepath.Join(dir, "bin", "systemd-run"), Systemctl: filepath.Join(dir, "bin", "systemctl"), MemoryMax: 64 << 20}
	sp, err := executor.NewSpool(filepath.Join(dir, "spool"), exe, scope)
	if err != nil {
		t.Fatal(err)
	}
	sp.Tracer = lateTracer{path: traced}
	// The job's processes: they run until the test says the job is done.
	sp.Busy = func(string, int) bool {
		_, err := os.Stat(jobDone)
		return err != nil
	}
	opts := options(t, "http://"+ln.Addr().String(), root)
	opts.Spool, opts.Scope, opts.Home = sp, scope, home
	opts.Env = append(os.Environ(), "HOME="+home)
	c, err := device.New(opts)
	if err != nil {
		t.Fatal(err)
	}
	rctx, stop := context.WithCancel(ctx)
	runDone := make(chan struct{})
	go func() { _ = c.Run(rctx); close(runDone) }()
	t.Cleanup(func() {
		stop()
		select {
		case <-runDone:
		case <-time.After(10 * time.Second):
		}
	})

	waitFile("started")
	// The plugin has the exit; now the job ends, and the trace follows.
	if err := os.WriteFile(jobDone, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var pyErr error
	select {
	case pyErr = <-pyDone:
	case <-ctx.Done():
		pyErr = ctx.Err()
	}
	t.Logf("plugin side:\n%s", out)
	if pyErr != nil {
		t.Fatalf("plugin side failed: %v", pyErr)
	}
	if strings.Contains(out.String(), "skipped") {
		t.Fatalf("the plugin side skipped the test (a Hermes with tools/created_paths.py is needed: set HERMES_PYTHON and HERMES_AGENT_SRC)")
	}
}
