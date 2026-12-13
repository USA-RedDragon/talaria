package cmd_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// The startup test runs the real hub (the binary the release builds) against fake gateways that hold what
// a busy hub has: two backends, 22 pinned chats past the newest page and
// more than 200 chats. The hub starts twice on one database, because the
// second start is the one that has the first one's copies of the chats (v0.26.164
// panicked there, right after the gateways opened). It must serve /healthz and
// the sidebar, with every pin, for HUB_STARTUP_FOR (30 s) and never panic.
//
// HUB_STARTUP_BIN runs a binary already built instead (a wrapper script that
// runs a container image works too: the hub is started with CONFIG set to its
// config file and the database next to it).
const (
	startupUser    = "alice"
	startupPins    = 22
	startupChats   = 260 // per backend, more than the 200 of the newest page
	startupBackend = 2
)

type startupHub struct {
	cmd  *exec.Cmd
	url  string
	logs *syncBuffer
	// exited is closed when the hub ends, exitErr then says how.
	exited  chan struct{}
	exitErr error
	client  *http.Client
	csrf    string
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func freePort(t *testing.T) int {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatalf("listener address %v is not TCP", l.Addr())
	}
	return addr.Port
}

// hubBinary is the binary to run: HUB_STARTUP_BIN, or one built from this module.
func hubBinary(t *testing.T, dir string) string {
	t.Helper()
	if p := os.Getenv("HUB_STARTUP_BIN"); p != "" {
		return p
	}
	out := filepath.Join(dir, "talaria-hub")
	b := exec.CommandContext(t.Context(), "go", "build", "-o", out, "..")
	if msg, err := b.CombinedOutput(); err != nil {
		t.Fatalf("build the hub: %v\n%s", err, msg)
	}
	return out
}

func startHub(t *testing.T, dir, bin string, port int, backends []string) *startupHub {
	t.Helper()
	var cfg strings.Builder
	fmt.Fprintf(&cfg, "http:\n  ipv4_host: 127.0.0.1\n  ipv6_host: \"\"\n  port: %d\n  public_url: http://127.0.0.1:%d\n", port, port)
	cfg.WriteString("auth:\n  mode: proxy\n  trusted_proxies: [127.0.0.1]\n  proxy:\n    auto_create: true\n")
	cfg.WriteString("shutdown:\n  drain_delay: 100ms\n  timeout: 10s\n")
	cfg.WriteString("updates:\n  check: false\n")
	cfg.WriteString("backends:\n")
	for i, u := range backends {
		fmt.Fprintf(&cfg, "  - id: b%d\n    name: Backend %d\n    url: %s\n    username: hermes\n    password: secret\n    everyone: true\n", i+1, i+1, u)
	}
	fmt.Fprintf(&cfg, "store:\n  driver: sqlite\n  path: %s\n", filepath.Join(dir, "hub.db"))
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(cfg.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	c := exec.CommandContext(t.Context(), bin)
	c.Dir = dir
	// The config file carries http.public_url; an inherited HUB_HTTP_PUBLIC_URL
	// (the reset-password command sets one for its own run) would override it.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "HUB_HTTP_PUBLIC_URL=") {
			c.Env = append(c.Env, kv)
		}
	}
	c.Env = append(c.Env, "CONFIG="+filepath.Join(dir, "config.yaml"))
	logs := &syncBuffer{}
	c.Stdout, c.Stderr = logs, logs
	c.Cancel = func() error { return c.Process.Signal(syscall.SIGTERM) }
	c.WaitDelay = 30 * time.Second
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	h := &startupHub{cmd: c, url: fmt.Sprintf("http://127.0.0.1:%d", port), logs: logs, exited: make(chan struct{}),
		client: &http.Client{Timeout: 20 * time.Second, Jar: jar,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	go func() { h.exitErr = c.Wait(); close(h.exited) }()
	t.Cleanup(func() {
		select {
		case <-h.exited:
		default:
			_ = c.Process.Signal(syscall.SIGKILL)
			<-h.exited
		}
	})
	return h
}

// stop ends the hub as Kubernetes does and says whether it left cleanly.
func (h *startupHub) stop(t *testing.T) {
	t.Helper()
	_ = h.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-h.exited:
		if h.exitErr != nil {
			t.Fatalf("the hub exited with %v after SIGTERM\n%s", h.exitErr, h.logs)
		}
	case <-time.After(40 * time.Second):
		t.Fatalf("the hub did not stop in 40 s\n%s", h.logs)
	}
}

func (h *startupHub) check(t *testing.T) {
	t.Helper()
	select {
	case <-h.exited:
		t.Fatalf("the hub exited: %v\n%s", h.exitErr, h.logs)
	default:
	}
	if s := h.logs.String(); strings.Contains(s, "panic:") || strings.Contains(s, "goroutine ") {
		t.Fatalf("the hub panicked:\n%s", s)
	}
}

func (h *startupHub) do(method, path string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(context.Background(), method, h.url+path, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Remote-User", startupUser)
	req.Header.Set("Origin", h.url)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", h.csrf)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	return resp.StatusCode, data, err
}

func (h *startupHub) waitHealthy(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		h.check(t)
		if code, _, err := h.do(http.MethodGet, "/healthz", nil); err == nil && code == http.StatusOK {
			h.login(t)
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("the hub was not healthy in 60 s\n%s", h.logs)
}

// login starts a session the way the proxy in front of the hub does.
func (h *startupHub) login(t *testing.T) {
	t.Helper()
	if code, body, err := h.do(http.MethodGet, "/auth/login", nil); err != nil || code >= 400 {
		t.Fatalf("login = %d, %v, %.300s\n%s", code, err, body, h.logs)
	}
	code, body, err := h.do(http.MethodGet, "/api/me", nil)
	var me struct {
		CSRF string `json:"csrf"`
	}
	if err != nil || code != http.StatusOK || json.Unmarshal(body, &me) != nil || me.CSRF == "" {
		t.Fatalf("GET /api/me = %d, %v, %.300s\n%s", code, err, body, h.logs)
	}
	h.csrf = me.CSRF
}

type sidebarChat struct {
	ID        string `json:"id"`
	BackendID string `json:"backend_id"`
	Pinned    bool   `json:"pinned"`
}

// sidebar reads the chat list and returns the chats and the pinned ones among them.
func (h *startupHub) sidebar(t *testing.T) (all []sidebarChat, pinned map[string]bool) {
	t.Helper()
	code, data, err := h.do(http.MethodGet, "/api/sessions", nil)
	if err != nil || code != http.StatusOK {
		t.Fatalf("GET /api/sessions = %d, %v, %.300s\n%s", code, err, data, h.logs)
	}
	if err := json.Unmarshal(data, &all); err != nil {
		t.Fatalf("the sidebar is not a chat list: %v: %.300s", err, data)
	}
	pinned = map[string]bool{}
	for _, c := range all {
		if c.Pinned {
			pinned[c.BackendID+"/"+c.ID] = true
		}
	}
	return all, pinned
}

func TestHubStartsWithBusyHubData(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("runs the hub for 30 s")
	}
	runFor := 30 * time.Second
	if s := os.Getenv("HUB_STARTUP_FOR"); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			t.Fatal(err)
		}
		runFor = d
	}
	dir := t.TempDir()
	bin := hubBinary(t, dir)

	// Two backends with 260 chats each. The newest page holds 200, so the
	// 11 oldest chats of each are the pins, 22 in all.
	now := float64(time.Now().Unix())
	var urls []string
	var pins []string
	for b := 1; b <= startupBackend; b++ {
		gw := gatewaytest.New("hermes", "secret")
		t.Cleanup(gw.Close)
		gw.SetNoSessionIDs(false)
		for i := range startupChats {
			id := fmt.Sprintf("b%d-c%03d", b, i)
			gw.AddSession(&gatewaytest.Session{ID: id, Title: "Chat " + id, Live: true,
				StartedAt: now - 7200 - float64(i*60), LastActiveAt: now - float64(i*60)})
			if i >= startupChats-startupPins/startupBackend {
				pins = append(pins, fmt.Sprintf("b%d/%s", b, id))
			}
		}
		urls = append(urls, gw.URL())
	}
	if len(pins) != startupPins {
		t.Fatalf("%d pins, want %d", len(pins), startupPins)
	}

	// First start: an empty database. Pin the chats.
	h := startHub(t, dir, bin, freePort(t), urls)
	h.waitHealthy(t)
	for _, p := range pins {
		backend, id, _ := strings.Cut(p, "/")
		if code, body, err := h.do(http.MethodPost, "/api/sessions/"+backend+"/"+id+"/pin", map[string]bool{"pinned": true}); err != nil || code != http.StatusNoContent {
			t.Fatalf("pin %s = %d, %v, %s", p, code, err, body)
		}
	}
	waitPinsShown(t, h, pins)
	h.stop(t)

	// Second start, on the first one's database: the copies of the chats are
	// in the store, as on a restart in production.
	h = startHub(t, dir, bin, freePort(t), urls)
	h.waitHealthy(t)
	end := time.Now().Add(runFor)
	for time.Now().Before(end) {
		h.check(t)
		if code, _, err := h.do(http.MethodGet, "/healthz", nil); err != nil || code != http.StatusOK {
			t.Fatalf("/healthz = %d, %v\n%s", code, err, h.logs)
		}
		all, pinned := h.sidebar(t)
		if len(all) <= 200 {
			t.Fatalf("the sidebar holds %d chats, want more than 200", len(all))
		}
		for _, p := range pins {
			if !pinned[p] {
				t.Fatalf("pin %s is not in the sidebar (%d chats, %d pinned)\n%s", p, len(all), len(pinned), h.logs)
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	h.check(t)
	h.stop(t)
}

// waitPinsShown waits for the first start's sidebar to show every pin.
func waitPinsShown(t *testing.T, h *startupHub, pins []string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		h.check(t)
		_, pinned := h.sidebar(t)
		missing := 0
		for _, p := range pins {
			if !pinned[p] {
				missing++
			}
		}
		if missing == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d pins are not in the sidebar\n%s", missing, len(pins), h.logs)
		}
		time.Sleep(300 * time.Millisecond)
	}
}
