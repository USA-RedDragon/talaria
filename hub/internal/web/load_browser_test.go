package web_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/claude"
	"github.com/USA-RedDragon/talaria/hub/internal/claude/claudetest"
	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

// A page of a big account (about 2700 chats, 22 pins, chats running) loads once,
// opens a few streams and asks for a few things, and is then idle: the main
// thread is not taken for more than half of any 2 s window. The freeze of a
// release that looped (the page redrew, asked, and was pushed again) shows here
// as busy windows, loads or requests. testdata/load/run.js drives the real page
// in headless Chrome and Firefox.
func TestBigAccountLoadsQuietlyChrome(t *testing.T) {
	t.Parallel()
	bigAccountPage(t, chromePath(t))
}

func TestBigAccountLoadsQuietlyFirefox(t *testing.T) {
	t.Parallel()
	bigAccountPage(t, firefoxPath(t))
}

func bigAccountPage(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	var e *hubEnv
	var lk sync.RWMutex
	setupIntoService(&e, &lk, t, func(cfg *config.Config, o *web.Options, _ *store.Store) {
		o.Version = "v-big"
		cfg.Claude.Admins = []string{claudeAdminPC}
		admins, _ := cfg.Claude.AdminMap()
		d := gateway.NewDialer(gateway.Credentials{BaseURL: cfg.Backends[0].URL, Provider: providerBasic, Username: clientID, Password: "pw"})
		o.Claude = claude.New(claude.Options{Access: lateAccess{&e, &lk}, Admins: admins, Requesters: map[string]device.Requester{"pc": d}})
	}, func(o *service.Options) {
		o.ListRefreshEvery, o.ListMinGap, o.ListResync = time.Hour, 50*time.Millisecond, time.Hour
	})
	e.gw.PushLists()
	// The chat the page opens runs on the Claude pool, as Jacob's do: its status
	// line asks the page for the account its next turn runs on.
	plugin := claudetest.New(e.gw)
	plugin.Pool = claude.Pool{Account: "account1"}
	e.gw.AddSession(&gatewaytest.Session{ID: "s1", Title: titleFirst, Live: true, StartedAt: 100, Provider: pinnedProv, Model: "claude-opus-5-5"})
	msgs := []map[string]any{{kRole: roleUser, kText: textHello}, {kRole: roleAssistant, kText: textHiThere}}
	const chats = 2700
	for i := 0; i < chats; i++ {
		e.gw.AddSession(&gatewaytest.Session{ID: fmt.Sprintf("big-%04d", i), Title: fmt.Sprintf("Chat number %d about something", i), Live: i < 40,
			Running: i%9 == 0 && i < 300, StartedAt: float64(1000 + i), Messages: msgs})
	}
	c := client(t)
	m := login(t, e, c)
	for i := 0; i < 22; i++ {
		if s := apiJSON(t, c, http.MethodPost, fmt.Sprintf("%s/api/sessions/pc/big-%04d/pin", e.url, i*7), m.CSRF, map[string]bool{keyPinned: true}, nil); s != http.StatusNoContent {
			t.Fatalf("pin = %d", s)
		}
	}
	var pages, api, streams atomic.Int64
	live := *e.front.h.Load()
	e.front.to(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/":
			pages.Add(1)
		case strings.HasSuffix(p, "/events") || p == "/api/stream":
			streams.Add(1)
		case strings.HasPrefix(p, "/api/"):
			api.Add(1)
		}
		live.ServeHTTP(w, r)
	}))
	poke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]int64{"pages": pages.Load(), "api": api.Load(), "streams": streams.Load()})
	}))
	t.Cleanup(poke.Close)
	pages.Store(0)
	api.Store(0)
	streams.Store(0)
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "load", "run.js"), bin, e.url, t.TempDir(), poke.URL)
	// No CDP_TIMEOUT_MS override: every call keeps the shared bound (30 s, or
	// the CI value). A frozen page still fails the test, with the browser's
	// stderr tail, but a cold browser start under load is not a freeze; a 5 s
	// cap here failed the launch and the first BiDi/CDP calls on busy runners.
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
