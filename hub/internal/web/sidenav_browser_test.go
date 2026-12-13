package web_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/device/devicetest"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/insights"
	"github.com/USA-RedDragon/talaria/hub/internal/memory"
	"github.com/USA-RedDragon/talaria/hub/internal/memory/memorytest"
	"github.com/USA-RedDragon/talaria/hub/internal/scheduled"
	"github.com/USA-RedDragon/talaria/hub/internal/scheduled/scheduledtest"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

// The Scheduled/Memory/Leftovers block is fixed at the bottom of the
// sidebar and the phone drawer while a long chat list scrolls above it, the
// last chat scrolls fully into view above it, and the Memory count shows
// only with changes waiting for approval. testdata/sidenav/run.js drives the
// real page at 1280 and 390 px. SIDENAV_SHOTS, when set to a folder, makes
// the Chrome run save screenshots there.
func TestSidebarNavBlockChrome(t *testing.T) {
	t.Parallel()
	sideNav(t, chromePath(t))
}

func TestSidebarNavBlockFirefox(t *testing.T) {
	t.Parallel()
	sideNav(t, firefoxPath(t))
}

const (
	sideMemoryFile = "/data/memories/MEMORY.md"
	sideUserFile   = "/data/memories/USER.md"
	phasePending   = "pending"
	phaseClear     = "clear"
)

func sideNav(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	// Memory (one change waiting), Scheduled (two jobs) and Leftovers
	// (files an agent left), so the whole block shows.
	notes := hub.Notes{Targets: map[string]hub.NoteStore{
		hub.TargetMemory: {File: sideMemoryFile, Limit: 2200, Enabled: true, Entries: []string{"a note"}},
		hub.TargetUser:   {File: sideUserFile, Limit: 1375, Enabled: true},
	}, Pending: []hub.PendingNote{{ID: "p1", Target: hub.TargetMemory, Changes: []hub.NoteChange{{Action: "add", Content: "a proposed note"}}}}}
	mem := memorytest.NewPlugin(notes)
	t.Cleanup(mem.Close)
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	pub, _ := key.Public().(ed25519.PublicKey)
	var e *hubEnv
	var lk sync.RWMutex
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		b := cfg.Backends[0]
		d := gateway.NewDialer(gateway.Credentials{BaseURL: b.URL, Provider: providerBasic, Username: b.Username, Password: b.Password})
		m, err := memory.New(memory.Options{Access: lateAccess{&e, &lk}, Backends: cfg.Backends, Requesters: map[string]device.Requester{"pc": mem}})
		if err != nil {
			t.Fatal(err)
		}
		opts.Memory = m
		opts.Scheduled = scheduled.New(scheduled.Options{Access: lateAccess{&e, &lk}, Backends: cfg.Backends, Requesters: map[string]scheduled.Requester{"pc": d}})
		opts.Insights = insights.New(insights.Options{Access: lateAccess{&e, &lk}, Requesters: map[string]device.Requester{"pc": d}})
		opts.Files = fakeFiles{}
	})
	dash := scheduledtest.New(e.gw)
	dash.Add(map[string]any{"id": "j1", fieldName: "Chapter watch", "schedule_display": schedEvery3h})
	dash.Add(map[string]any{"id": "j2", fieldName: "Morning digest", "schedule_display": "every day at 9:00 AM"})
	plugin := devicetest.NewPlugin(e.gw, "pc", pub)
	plugin.SetLeftovers(leftoverFixture(time.Now()))
	now := time.Now()
	for i := range 45 {
		e.gw.AddSession(&gatewaytest.Session{ID: fmt.Sprintf("c%02d", i), Title: fmt.Sprintf("Chat number %02d", i), Live: true,
			StartedAt: float64(now.Add(-time.Duration(i+1) * 5 * time.Minute).Unix()),
			Messages:  []map[string]any{{kRole: roleUser, kText: "hi"}, {kRole: roleAssistant, kText: textHello}}})
	}
	run := func(phase string) {
		t.Helper()
		cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "sidenav", "run.js"), bin, e.url, t.TempDir(), phase)
		if shots := os.Getenv("SIDENAV_SHOTS"); shots != "" && phase == phasePending {
			cmd.Env = append(os.Environ(), "SIDENAV_SHOTS="+shots)
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", phase, err, out)
		}
	}
	run(phasePending)
	// Approve the one waiting change: the count goes away, the block stays.
	api := client(t)
	m := login(t, e, api)
	if s := apiJSON(t, api, http.MethodPost, e.url+"/api/memory/pc/pending/p1/approve", m.CSRF, map[string]string{}, nil); s != http.StatusOK {
		t.Fatalf("approve = %d", s)
	}
	run(phaseClear)
}
