package device_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/executor"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
)

func TestLateTraceSurvivesDaemonStopAndUnacknowledgedDelivery(t *testing.T) {
	t.Parallel()
	root, state := t.TempDir(), t.TempDir()
	sp := durableTraceSpool(t, state)
	path := filepath.Join(root, "out")
	sp.Tracer = lateTracer{path: path}
	var busy atomic.Bool
	busy.Store(true)
	sp.Busy = func(string, int) bool { return busy.Load() }

	const rid = "df26dd05873c11f39c571c34cb71b3914"
	exited := make(chan struct{})
	resumed := make(chan protocol.Exit, 1)
	reports := make(chan protocol.LateTrace, 4)
	var deliveries atomic.Int32
	f := &resumeHub{t: t, grace: 30, caps: []string{protocol.CapabilityLateTrace, protocol.CapabilityLateTraceAck}}
	f.resumeFor = func(leg int32) []protocol.ResumeCommand {
		if leg == 2 {
			return []protocol.ResumeCommand{{ID: rid}}
		}
		return nil
	}
	f.handle = func(ctx context.Context, leg int32, conn *websocket.Conn) {
		if leg == 1 {
			writeJSON(ctx, conn, protocol.Exec{Type: protocol.TypeExec, ID: rid, Timeout: 60, Cwd: root, Cmd: "mkdir out", LateTrace: true, LateTraceDurable: true})
		}
		for {
			typ, data, err := readMsg(ctx, conn)
			if err != nil {
				return
			}
			switch typ {
			case protocol.TypeExit:
				var exit protocol.Exit
				if json.Unmarshal(data, &exit) == nil && leg == 1 && exit.ID == rid {
					if exit.Code != 0 || exit.Trace != nil {
						t.Errorf("unexpected command exit: %+v", exit)
					}
					close(exited)
				} else if leg == 2 && exit.ID == rid {
					resumed <- exit
				}
			case protocol.TypeTrace:
				var tr protocol.LateTrace
				if err := json.Unmarshal(data, &tr); err != nil {
					t.Error(err)
					return
				}
				reports <- tr
				if deliveries.Add(1) == 1 {
					return
				}
				writeJSON(ctx, conn, protocol.TraceAck{Type: protocol.TypeTraceAck, ID: rid})
			}
		}
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	opts := options(t, srv.URL, root)
	opts.Spool, opts.Scope = sp, sp.Scope
	first := startDaemon(t, opts)
	wait(t, exited)
	first.stop()
	startDaemon(t, opts)
	select {
	case exit := <-resumed:
		if exit.Trace != nil {
			t.Fatalf("adopted command finalized a watch still owned by the late spool: %+v", exit.Trace)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("did not get the resumed command exit")
	}
	busy.Store(false)
	for range 2 {
		select {
		case tr := <-reports:
			if tr.ID != rid || !tr.Ack || tr.Trace == nil || len(tr.Trace.Created) != 1 || tr.Trace.Created[0].Path != path {
				t.Fatalf("unexpected replay: %+v", tr)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("late trace lost: got %d deliveries, want a report after daemon restart and again after an unacknowledged send", deliveries.Load())
		}
	}
	waitFor(t, "the acknowledgment to clear the persisted report", func() bool {
		items, ok := readLateSpool(t, sp)
		return ok && len(items) == 0
	})
}

func TestLateReportIsSpoolableWithoutAnExecLeg(t *testing.T) {
	t.Parallel()
	root, state := t.TempDir(), t.TempDir()
	sp := durableTraceSpool(t, state)
	path := filepath.Join(root, "out")
	sp.Tracer = lateTracer{path: path}
	var busy, offline atomic.Bool
	busy.Store(true)
	sp.Busy = func(string, int) bool { return busy.Load() }
	const rid = "887575fb52ec465f99df336935952a21"
	enteredOffline := make(chan struct{}, 1)
	got := make(chan protocol.LateTrace, 1)
	f := &resumeHub{t: t, grace: 30, caps: []string{protocol.CapabilityLateTrace, protocol.CapabilityLateTraceAck}}
	f.handle = func(ctx context.Context, leg int32, conn *websocket.Conn) {
		if leg == 1 {
			writeJSON(ctx, conn, protocol.Exec{Type: protocol.TypeExec, ID: rid, Timeout: 60, Cwd: root, Cmd: "mkdir out", LateTrace: true, LateTraceDurable: true})
		}
		for {
			typ, data, err := readMsg(ctx, conn)
			if err != nil {
				return
			}
			if leg == 1 && typ == protocol.TypeExit {
				var e protocol.Exit
				if err := json.Unmarshal(data, &e); err != nil || e.ID != rid || e.Code != 0 || e.Trace != nil {
					t.Errorf("unexpected exit: %s (%v)", data, err)
				}
				offline.Store(true)
				return
			}
			if typ == protocol.TypeTrace {
				var tr protocol.LateTrace
				if err := json.Unmarshal(data, &tr); err != nil {
					t.Error(err)
					return
				}
				got <- tr
				writeJSON(ctx, conn, protocol.TraceAck{Type: protocol.TypeTraceAck, ID: rid})
			}
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if offline.Load() {
			select {
			case enteredOffline <- struct{}{}:
			default:
			}
			http.Error(w, "offline", http.StatusBadGateway)
			return
		}
		f.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	opts := options(t, srv.URL, root)
	opts.Spool, opts.Scope = sp, sp.Scope
	opts.MinBackoff, opts.MaxBackoff = 200*time.Millisecond, 500*time.Millisecond
	t.Cleanup(func() {
		if t.Failed() {
			data, err := os.ReadFile(filepath.Join(sp.Dir, "late-traces.json"))
			t.Logf("late spool: %s (%v)", data, err)
		}
	})
	first := startDaemon(t, opts)
	wait(t, enteredOffline)
	busy.Store(false)
	waitFor(t, "late report persisted while the gateway was offline", func() bool {
		items, _ := readLateSpool(t, sp)
		return len(items) == 1 && items[0].ID == rid && items[0].Trace != nil && len(items[0].Trace.Created) == 1
	})
	first.stop()
	offline.Store(false)
	startDaemon(t, opts)
	select {
	case tr := <-got:
		if tr.ID != rid || !tr.Ack || tr.Trace == nil || len(tr.Trace.Created) != 1 || tr.Trace.Created[0].Path != path {
			t.Fatalf("unexpected replay: %+v", tr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the report persisted offline was not replayed")
	}
	waitFor(t, "the acknowledgment to clear the persisted report", func() bool {
		items, ok := readLateSpool(t, sp)
		return ok && len(items) == 0
	})
}

func readLateSpool(t *testing.T, sp *executor.Spool) ([]protocol.LateTrace, bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(sp.Dir, "late-traces.json"))
	if os.IsNotExist(err) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	var items []protocol.LateTrace
	if err := json.Unmarshal(data, &items); err != nil {
		t.Fatal(err)
	}
	return items, true
}

const (
	testLateSystemdRun = "#!/bin/sh\nwhile [ \"$1\" != -- ]; do shift; done\nshift\nexec \"$@\"\n"
	testLateSystemctl  = "#!/bin/sh\nexit 0\n"
)

func durableTraceSpool(t *testing.T, state string) *executor.Spool {
	t.Helper()
	for name, body := range map[string]string{
		"systemd-run": testLateSystemdRun,
		"systemctl":   testLateSystemctl,
	} {
		if err := os.WriteFile(filepath.Join(state, name), []byte(body), 0o700); err != nil { //nolint:gosec // a script of this test
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	scope := &executor.Scope{SystemdRun: filepath.Join(state, "systemd-run"), Systemctl: filepath.Join(state, "systemctl"), MemoryMax: 64 << 20}
	sp, err := executor.NewSpool(filepath.Join(state, "commands"), exe, scope)
	if err != nil {
		t.Fatal(err)
	}
	return sp
}
