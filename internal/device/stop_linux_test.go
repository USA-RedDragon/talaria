//go:build linux

package device_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/executor"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
)

// TestStopDoesNotWaitForLateTraces is a service stop while a finished
// command's background job still runs: its late trace (docs/protocol.md
// 4.12) waits for the job, for up to a day, but the daemon must stop at once
// and leave the job to the next one. Before the fix Run waited for every
// pending late trace, so systemd killed the daemon after its 90 s stop
// timeout and the device was away for that long.
func TestStopDoesNotWaitForLateTraces(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root := filepath.Join(dir, "work")
	for _, d := range []string{root, filepath.Join(dir, "spool"), filepath.Join(dir, "bin")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{
		"systemd-run": "#!/bin/sh\nwhile [ \"$1\" != -- ]; do shift; done\nshift\nexec \"$@\"\n",
		"systemctl":   "#!/bin/sh\nexit 0\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, "bin", name), []byte(body), 0o700); err != nil { //nolint:gosec // a script of this test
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
	sp.Tracer = lateTracer{path: filepath.Join(root, "out")}
	// The background job never ends during the test.
	sp.Busy = func(string, int) bool { return true }

	exited := make(chan struct{})
	f := &resumeHub{grace: 30, caps: []string{protocol.CapabilityLateTrace}}
	f.handle = func(ctx context.Context, n int32, conn *websocket.Conn) {
		if n == 1 {
			writeJSON(ctx, conn, protocol.Exec{Type: protocol.TypeExec, ID: "1", Timeout: 60, Cwd: root, Cmd: "echo started", LateTrace: true})
			for {
				typ, data, err := readMsg(ctx, conn)
				if err != nil {
					return
				}
				if typ == protocol.TypeExit {
					var e protocol.Exit
					_ = json.Unmarshal(data, &e)
					if e.ID == "1" {
						close(exited)
						break
					}
				}
			}
		}
		<-ctx.Done()
	}
	f.t = t
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	opts := options(t, srv.URL, root)
	opts.Spool, opts.Scope = sp, scope
	d := startDaemon(t, opts)
	wait(t, exited)

	start := time.Now()
	d.cancel()
	select {
	case <-d.done:
	case <-time.After(5 * time.Second):
		t.Fatalf("Run did not return %v after the stop: it waits for the late trace of a finished command", time.Since(start))
	}
	if took := time.Since(start); took > time.Second {
		t.Errorf("Run took %v to stop; want under 1s", took)
	}
}
