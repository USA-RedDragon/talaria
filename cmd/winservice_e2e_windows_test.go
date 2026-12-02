//go:build windows

package cmd_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/hubapi"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
)

const (
	e2eEnv    = "TALARIA_WINDOWS_E2E_EXE"
	e2eDevice = "d_e2e"
	e2eName   = "e2e"
)

// e2eHub is a hub that pairs at once and takes the exec leg.
type e2eHub struct {
	t      *testing.T
	hellos atomic.Int32
}

func (h *e2eHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(v); err != nil {
			h.t.Error(err)
		}
	}
	switch r.URL.Path {
	case hubapi.PathPair:
		reply(hubapi.PairStart{DeviceCode: "dc", UserCode: "ABCD-EFGH", VerificationURI: "http://" + r.Host + "/device/pair", ExpiresIn: 600, Interval: 1})
	case hubapi.PathPairExchange:
		reply(hubapi.PairResult{Token: "hdt_e2e", DeviceID: e2eDevice, DeviceName: e2eName, Backend: "main"})
	case hubapi.PathWhoami:
		reply(hubapi.Whoami{DeviceID: e2eDevice, DeviceName: e2eName, User: "alice", Backend: "main"})
	case hubapi.PathExecLeg:
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		ctx := r.Context()
		if _, _, err := conn.Read(ctx); err != nil {
			return
		}
		h.hellos.Add(1)
		b, err := json.Marshal(protocol.Welcome{Type: protocol.TypeWelcome, Version: protocol.Version, DeviceID: e2eDevice, Name: e2eName})
		if err != nil {
			h.t.Error(err)
			return
		}
		_ = conn.Write(ctx, websocket.MessageText, b)
		_ = conn.Write(ctx, websocket.MessageText, []byte(`{"type":"resume","commands":[]}`))
		for {
			if _, _, err := conn.Read(ctx); err != nil {
				return
			}
		}
	default:
		http.NotFound(w, r)
	}
}

func runExe(t *testing.T, exe string, timeout time.Duration, args ...string) (string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()
	var out bytes.Buffer
	c := exec.CommandContext(ctx, exe, args...) //nolint:gosec // the talaria.exe that the CI job built
	c.Stdout, c.Stderr = &out, &out
	err := c.Run()
	return out.String(), err
}

// TestWindowsSetupStartsTheTaskAndExits runs the real install on a real
// Windows: setup must register the scheduled task, start it, wait for the
// daemon to reach the hub, and exit, with the daemon still connected
// afterwards. It changes the user's scheduled task talaria, so it only runs
// when TALARIA_WINDOWS_E2E_EXE names a talaria.exe (the CI job sets it).
func TestWindowsSetupStartsTheTaskAndExits(t *testing.T) { //nolint:paralleltest // one task named talaria
	exe := os.Getenv(e2eEnv)
	if exe == "" {
		t.Skipf("set %s to the talaria.exe to install", e2eEnv)
	}
	hub := &e2eHub{t: t}
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		out, err := runExe(t, exe, time.Minute, "setup", "--uninstall")
		t.Logf("uninstall: %v\n%s", err, out)
	})

	out, err := runExe(t, exe, 3*time.Minute, "setup", srv.URL, "--name", e2eName, "--shell", "git-bash", "--no-browser", "--no-shell-check", "--wait", "0")
	t.Logf("setup: %v\n%s", err, out)
	if err != nil {
		t.Fatalf("setup failed: %v", err)
	}
	for _, want := range []string{"talaria is running in the background; you can close this window", "talaria is connected to " + srv.URL} {
		if !strings.Contains(out, want) {
			t.Errorf("setup output lacks %q", want)
		}
	}
	// Setup has exited, as closing its window would end it. The daemon
	// belongs to the scheduled task and keeps running.
	q, _ := runExe(t, "schtasks.exe", time.Minute, "/Query", "/TN", "talaria", "/FO", "CSV", "/NH")
	if !strings.Contains(q, `"Running"`) {
		t.Errorf("the task is not running after setup exited: %s", q)
	}
	time.Sleep(5 * time.Second)
	status, err := runExe(t, exe, time.Minute, "status")
	t.Logf("status: %v\n%s", err, status)
	for _, want := range []string{"Background service: scheduled task talaria is running", "Daemon: connected to " + srv.URL} {
		if !strings.Contains(status, want) {
			t.Errorf("talaria status lacks %q", want)
		}
	}
	if hub.hellos.Load() < 1 {
		t.Error("the daemon never connected to the hub")
	}
}
