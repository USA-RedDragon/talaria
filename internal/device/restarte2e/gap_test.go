//go:build linux

package restarte2e_test

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/hubapi"
	"github.com/USA-RedDragon/talaria/internal/tokenstore"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
)

// gapHub plays the hub and the plugin for TestRestartGap: it answers each
// exec leg's hello, runs one background job on the first leg, and records
// when each leg connected and dropped.
type gapHub struct {
	bearer string
	root   string
	mu     sync.Mutex
	up     []time.Time
	down   []time.Time
	exited chan struct{}
	once   sync.Once
}

func (g *gapHub) times() (up, down []time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]time.Time{}, g.up...), append([]time.Time{}, g.down...)
}

func (g *gapHub) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path != hubapi.PathExecLeg || req.Header.Get("Authorization") != "Bearer "+g.bearer {
		http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
		return
	}
	conn, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	defer func() { _ = conn.CloseNow() }()
	ctx := req.Context()
	if _, _, err := conn.Read(ctx); err != nil {
		return
	}
	send := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			panic(err)
		}
		_ = conn.Write(ctx, websocket.MessageText, b)
	}
	send(protocol.Welcome{Type: protocol.TypeWelcome, Version: protocol.Version, DeviceID: deviceID, Name: "gap",
		GraceSeconds: 60, Capabilities: []string{protocol.CapabilityLateTrace}})
	send(protocol.Resume{Type: protocol.TypeResume, Commands: []protocol.ResumeCommand{}})
	g.mu.Lock()
	first := len(g.up) == 0
	g.up = append(g.up, time.Now())
	g.mu.Unlock()
	if first {
		// A job whose start command exits at once while its background
		// process keeps running in the command's scope: its file trace
		// comes late, after the job ends.
		send(protocol.Exec{Type: protocol.TypeExec, ID: "bg", Timeout: 60, Cwd: g.root, LateTrace: true,
			Cmd: "sleep 600 >/dev/null 2>&1 & echo $! > bg.pid; echo started"})
	}
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			g.mu.Lock()
			g.down = append(g.down, time.Now())
			g.mu.Unlock()
			return
		}
		var m struct {
			Type string `json:"type"`
			ID   string `json:"id"`
			Seq  int64  `json:"seq"`
		}
		_ = json.Unmarshal(data, &m)
		switch {
		case m.Type == protocol.TypePing:
			send(protocol.Ping{Type: protocol.TypePong, Seq: m.Seq})
		case m.Type == protocol.TypeExit && m.ID == "bg":
			g.once.Do(func() { close(g.exited) })
		}
	}
}

// fakeFstrack serves the file tracking service's socket protocol: every
// watch reports nothing.
func fakeFstrack(t *testing.T, sock string) {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				rd := bufio.NewReader(c)
				n := 0
				for {
					line, err := rd.ReadBytes('\n')
					if err != nil {
						return
					}
					var r struct {
						Op string `json:"op"`
					}
					_ = json.Unmarshal(line, &r)
					var resp string
					switch r.Op {
					case "hello":
						resp = `{"ok":true,"version":1,"server":"gap","mode":"lsm"}`
					case "watch":
						n++
						resp = fmt.Sprintf(`{"ok":true,"id":"w%d"}`, n)
					default:
						resp = `{"ok":true,"report":{}}`
					}
					_, _ = c.Write([]byte(resp + "\n"))
				}
			}()
		}
	}()
}

// TestRestartGap measures how long a device is away while its service
// restarts, as talaria update restarts it, with a finished command whose
// background job still runs. TALARIA_E2E_BIN_A is the build to measure
// (default: this tree). It runs only with TALARIA_GAP_E2E=1 and a systemd
// user manager; TALARIA_GAP_MAX (seconds, default 2) is the longest gap it
// accepts.
func TestRestartGap(t *testing.T) { //nolint:paralleltest // one unit at a time
	if os.Getenv("TALARIA_GAP_E2E") != "1" {
		t.Skip("set TALARIA_GAP_E2E=1 to restart a real talaria run under systemd")
	}
	if os.Getenv("XDG_RUNTIME_DIR") == "" {
		t.Skip("no XDG_RUNTIME_DIR, so no systemd user manager")
	}
	maxGap := 2 * time.Second
	if s := os.Getenv("TALARIA_GAP_MAX"); s != "" {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			t.Fatal(err)
		}
		maxGap = time.Duration(f * float64(time.Second))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	dir := t.TempDir()
	h := &harness{t: t, ctx: ctx, dir: dir, root: filepath.Join(dir, "root"), state: filepath.Join(dir, "state"),
		target: filepath.Join(dir, "bin", "talaria"), pyOut: &syncBuilder{}, pyDone: make(chan error, 1)}
	for _, d := range []string{h.root, h.state, filepath.Dir(h.target)} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	h.repo = repo
	h.install(h.binary("TALARIA_E2E_BIN_A", "gap-a"))

	sock := filepath.Join(dir, "fstrack.sock")
	fakeFstrack(t, sock)
	var tb [16]byte
	_, _ = rand.Read(tb[:])
	bearer := "hdt_" + hex.EncodeToString(tb[:])
	g := &gapHub{bearer: bearer, root: h.root, exited: make(chan struct{})}
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: g, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	hub := ln.Addr().String()

	if _, err := tokenstore.New(false, filepath.Join(h.state, "token")).Save(tokenstore.Record{
		Hub: "http://" + hub, Token: bearer, DeviceID: deviceID, DeviceName: "gap", Backend: backendID,
	}); err != nil {
		t.Fatal(err)
	}
	cfgFile := filepath.Join(dir, "config.yaml")
	cfg := fmt.Sprintf(`log-level: debug
hub:
  url: http://%s
store:
  state-dir: %s
  keyring: false
device:
  roots: [%s]
gateway:
  splice: false
update:
  auto: false
usage:
  enabled: false
browser:
  enabled: false
fstrack:
  enabled: true
  socket: %s
reconnect:
  min-backoff: 200ms
  max-backoff: 2s
`, hub, h.state, h.root, sock)
	if err := os.WriteFile(cfgFile, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	h.unit = "talaria-gap-" + hex.EncodeToString(rnd[:]) + ".service"
	unitFile := filepath.Join(dir, h.unit)
	// The [Service] lines talaria setup writes.
	content := "[Unit]\nDescription=talaria restart gap test\n\n[Service]\nExecStart=" + h.target + " run -c " + cfgFile +
		"\nRestart=always\nRestartSec=5\nOOMPolicy=continue\n"
	if err := os.WriteFile(unitFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		h.ctx = context.Background()
		if b, err := os.ReadFile(filepath.Join(h.root, "bg.pid")); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil && pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
		h.systemctl("stop", h.unit)
		killLeft(t, filepath.Join(h.state, "commands"))
		h.systemctl("disable", "--runtime", h.unit)
		h.systemctl("daemon-reload")
	})
	h.systemctl("link", "--runtime", unitFile)
	h.systemctl("daemon-reload")
	h.systemctl("start", h.unit)

	select {
	case <-g.exited:
	case <-ctx.Done():
		h.report()
		t.Fatal("the background job's start command did not exit")
	}
	time.Sleep(500 * time.Millisecond)
	before := h.mainPID()
	asked := time.Now()
	h.systemctl("restart", h.unit)
	restarted := time.Since(asked)
	deadline := time.Now().Add(3 * time.Minute)
	for {
		up, _ := g.times()
		if len(up) >= 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	up, down := g.times()
	if len(up) < 2 || len(down) < 1 {
		h.report()
		t.Fatalf("the device did not come back: %d connects, %d drops", len(up), len(down))
	}
	gap := up[1].Sub(down[0])
	t.Logf("GAP pid %d -> %d: systemctl restart took %v; leg dropped %v after the restart call; away %v",
		before, h.mainPID(), restarted.Round(time.Millisecond), down[0].Sub(asked).Round(time.Millisecond),
		gap.Round(time.Millisecond))
	if gap > maxGap {
		h.report()
		t.Errorf("the device was away %v during the restart; want at most %v", gap, maxGap)
	}
}
