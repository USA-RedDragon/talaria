package web_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/claude"
	"github.com/USA-RedDragon/talaria/hub/internal/claude/claudetest"
	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/device/devicetest"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/insights"
	"github.com/USA-RedDragon/talaria/hub/internal/memory"
	"github.com/USA-RedDragon/talaria/hub/internal/memory/memorytest"
	"github.com/USA-RedDragon/talaria/hub/internal/scheduled"
	"github.com/USA-RedDragon/talaria/hub/internal/scheduled/scheduledtest"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

// These tests count the reads that reach Hermes (or the store): the lists
// that rarely change are answered from the hub's cache, and a change made
// through the hub drops it.

const claudeAdminPC = "alice=pc"

// titleFirst is the title of the chat most fixtures start with.
const titleFirst = "First"

type countInsights struct {
	*insights.Service
	all atomic.Int32
}

func (c *countInsights) AllLeftovers(ctx context.Context, user string) (hub.LeftoverReport, error) {
	c.all.Add(1)
	return c.Service.AllLeftovers(ctx, user)
}

func TestLeftoversCached(t *testing.T) {
	t.Parallel()
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	pub, _ := key.Public().(ed25519.PublicKey)
	var e *hubEnv
	var lk sync.RWMutex
	ci := &countInsights{}
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		b := cfg.Backends[0]
		d := gateway.NewDialer(gateway.Credentials{BaseURL: b.URL, Provider: providerBasic, Username: b.Username, Password: b.Password})
		ci.Service = insights.New(insights.Options{Access: lateAccess{&e, &lk}, Requesters: map[string]device.Requester{"pc": d}})
		opts.Insights = ci
		opts.Files = fakeFiles{}
	})
	plugin := devicetest.NewPlugin(e.gw, "pc", pub)
	plugin.SetLeftovers(leftoverFixture(time.Now()))
	c := client(t)
	m := login(t, e, c)
	for range 3 {
		if code := apiJSON(t, c, http.MethodGet, e.url+"/api/leftovers", "", nil, nil); code != http.StatusOK {
			t.Fatalf("leftovers = %d", code)
		}
	}
	if n := ci.all.Load(); n != 1 {
		t.Fatalf("reads = %d, want 1", n)
	}
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/leftovers/pc/delete", m.CSRF, delBody{chatRoot, pathOutBin}, nil); code != http.StatusOK {
		t.Fatalf("delete = %d", code)
	}
	var all hub.LeftoverReport
	if code := apiJSON(t, c, http.MethodGet, e.url+"/api/leftovers", "", nil, &all); code != http.StatusOK || len(all.Items) != 4 {
		t.Fatalf("after delete = %d %d items", code, len(all.Items))
	}
	if n := ci.all.Load(); n != 2 {
		t.Fatalf("reads after delete = %d, want 2", n)
	}
	// Another user has their own entry.
	bob := client(t)
	e.is.as("sub-bob", userBob, "family")
	login(t, e, bob)
	apiJSON(t, bob, http.MethodGet, e.url+"/api/leftovers", "", nil, nil)
	if n := ci.all.Load(); n != 3 {
		t.Fatalf("bob's first read = %d total, want 3", n)
	}
}

type countClaude struct {
	*claude.Service
	accounts atomic.Int32
}

func (c *countClaude) ClaudeAccounts(ctx context.Context, user, backendID string, usage bool) (hub.ClaudeAccounts, error) {
	c.accounts.Add(1)
	return c.Service.ClaudeAccounts(ctx, user, backendID, usage)
}

func TestClaudeAccountsAndPoolCached(t *testing.T) {
	t.Parallel()
	var e *hubEnv
	var lk sync.RWMutex
	cc := &countClaude{}
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		cfg.Backends[0].Users = []string{userAlice, userBob}
		cfg.Claude.Admins = []string{claudeAdminPC}
		admins, _ := cfg.Claude.AdminMap()
		d := gateway.NewDialer(gateway.Credentials{BaseURL: cfg.Backends[0].URL, Provider: providerBasic, Username: clientID, Password: "pw"})
		cc.Service = claude.New(claude.Options{Access: lateAccess{&e, &lk}, Admins: admins, Requesters: map[string]device.Requester{"pc": d}})
		opts.Claude = cc
	})
	plugin := claudetest.New(e.gw)
	alice := client(t)
	m := login(t, e, alice)
	acc, pool := e.url+"/api/claude/pc/accounts", e.url+"/api/claude/pc/pool?session=s1&model=m"
	for range 3 {
		if resp, _ := get(t, alice, acc); resp.StatusCode != http.StatusOK {
			t.Fatalf("accounts = %d", resp.StatusCode)
		}
		if resp, _ := get(t, alice, pool); resp.StatusCode != http.StatusOK {
			t.Fatalf("pool = %d", resp.StatusCode)
		}
	}
	if a, p := cc.accounts.Load(), plugin.CallCount("GET /pool"); a != 1 || p != 1 {
		t.Fatalf("reads: accounts %d pool %d, want 1 and 1 (%v)", a, p, plugin.Calls)
	}
	// A different query is a different entry.
	get(t, alice, acc+"?usage=1")
	if a := cc.accounts.Load(); a != 2 {
		t.Fatalf("usage=1 shared the plain entry: %d", a)
	}
	if resp, _ := do(t, alice, http.MethodPost, acc+"/account1/signin", m.CSRF, e.url); resp.StatusCode != http.StatusOK {
		t.Fatalf("sign in = %d", resp.StatusCode)
	}
	get(t, alice, acc)
	get(t, alice, pool)
	if a, p := cc.accounts.Load(), plugin.CallCount("GET /pool"); a != 3 || p != 2 {
		t.Fatalf("after a write: accounts %d pool %d, want 3 and 2", a, p)
	}
}

type countScheduled struct {
	hub.Scheduled
	jobs, runs atomic.Int32
}

func (c *countScheduled) Jobs(ctx context.Context, user string) (hub.Jobs, error) {
	c.jobs.Add(1)
	return c.Scheduled.Jobs(ctx, user)
}

func (c *countScheduled) RunChats(ctx context.Context, user string) (hub.Jobs, error) {
	c.runs.Add(1)
	return c.Scheduled.RunChats(ctx, user)
}

func TestScheduledCached(t *testing.T) {
	t.Parallel()
	var e *hubEnv
	var lk sync.RWMutex
	cs := &countScheduled{}
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		d := gateway.NewDialer(gateway.Credentials{BaseURL: cfg.Backends[0].URL, Provider: providerBasic, Username: clientID, Password: "pw"})
		cs.Scheduled = scheduled.New(scheduled.Options{Access: lateAccess{&e, &lk}, Backends: cfg.Backends,
			Requesters: map[string]scheduled.Requester{"pc": d}})
		opts.Scheduled = cs
	})
	dash := scheduledtest.New(e.gw)
	dash.Add(map[string]any{"id": "j1", fieldName: "Digest"})
	alice := client(t)
	m := login(t, e, alice)
	for range 3 {
		get(t, alice, e.url+"/api/scheduled")
		get(t, alice, e.url+"/api/scheduled/chats")
	}
	if j, r := cs.jobs.Load(), cs.runs.Load(); j != 1 || r != 1 {
		t.Fatalf("reads: jobs %d runs %d, want 1 and 1", j, r)
	}
	if resp, body := sendJSON(t, alice, http.MethodPut, e.url+"/api/scheduled/pc/jobs/j1", m.CSRF, map[string]string{fieldName: "Digest 2"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("update = %d %s", resp.StatusCode, body)
	}
	if _, body := get(t, alice, e.url+"/api/scheduled"); !strings.Contains(body, "Digest 2") {
		t.Fatalf("after update = %s", body)
	}
	get(t, alice, e.url+"/api/scheduled/chats")
	if j, r := cs.jobs.Load(), cs.runs.Load(); j != 2 || r != 2 {
		t.Fatalf("reads after update: jobs %d runs %d, want 2 and 2", j, r)
	}
}

type countMemory struct {
	*memory.Service
	backends atomic.Int32
}

func (c *countMemory) MemoryBackends(ctx context.Context, user string) ([]hub.MemoryBackend, error) {
	c.backends.Add(1)
	return c.Service.MemoryBackends(ctx, user)
}

func TestMemoryBackendsCached(t *testing.T) {
	t.Parallel()
	pc := memorytest.NewPlugin(hub.Notes{Targets: map[string]hub.NoteStore{
		hub.TargetMemory: {File: sideMemoryFile, Limit: 2200, Enabled: true},
		hub.TargetUser:   {File: sideUserFile, Limit: 1375, Enabled: true},
	}})
	t.Cleanup(pc.Close)
	cm := &countMemory{}
	var e *hubEnv
	var lk sync.RWMutex
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		m, err := memory.New(memory.Options{Access: lateAccess{&e, &lk}, Backends: cfg.Backends,
			Requesters: map[string]device.Requester{"pc": pc, backendHome: pc}})
		if err != nil {
			t.Fatal(err)
		}
		cm.Service = m
		opts.Memory = cm
	})
	c := client(t)
	m := login(t, e, c)
	for range 3 {
		if code := apiJSON(t, c, http.MethodGet, e.url+"/api/memory", "", nil, nil); code != http.StatusOK {
			t.Fatalf("memory = %d", code)
		}
	}
	if n := cm.backends.Load(); n != 1 {
		t.Fatalf("reads = %d, want 1", n)
	}
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/memory/pc/notes/memory/add", m.CSRF, map[string]string{fieldContent: "x"}, nil); code != http.StatusOK {
		t.Fatalf("add = %d", code)
	}
	apiJSON(t, c, http.MethodGet, e.url+"/api/memory", "", nil, nil)
	if n := cm.backends.Load(); n != 2 {
		t.Fatalf("reads after a write = %d, want 2", n)
	}
}

type countDevices struct {
	*store.Store
	reads atomic.Int32
}

func (c *countDevices) Devices(ctx context.Context, user string) ([]hub.Device, error) {
	c.reads.Add(1)
	return c.Store.Devices(ctx, user)
}

func TestDevicesCached(t *testing.T) {
	t.Parallel()
	cd := &countDevices{}
	e := setupWith(t, func(cfg *config.Config, opts *web.Options, st *store.Store) {
		cfg.Backends[0].Devices = true
		cd.Store = st
		opts.Devices = cd
	})
	c := client(t)
	m := login(t, e, c)
	for range 3 {
		if code := apiJSON(t, c, http.MethodGet, e.url+"/api/devices", "", nil, nil); code != http.StatusOK {
			t.Fatalf("devices = %d", code)
		}
	}
	if n := cd.reads.Load(); n != 1 {
		t.Fatalf("reads = %d, want 1", n)
	}
	apiJSON(t, c, http.MethodPost, e.url+"/api/devices/nope/dismiss-address", m.CSRF, map[string]string{}, nil)
	apiJSON(t, c, http.MethodGet, e.url+"/api/devices", "", nil, nil)
	if n := cd.reads.Load(); n != 2 {
		t.Fatalf("reads after a write = %d, want 2", n)
	}
}

// A review that ends changes the leftovers with no request of the page's
// to the hub, so the page's read of its end must show them.
func TestLeftoversShowAReviewsEnd(t *testing.T) {
	t.Parallel()
	e, plugin := setupLeftovers(t)
	plugin.SetLeftovers(leftoverFixture(time.Now()))
	c := client(t)
	login(t, e, c)
	var all hub.LeftoverReport
	apiJSON(t, c, http.MethodGet, e.url+"/api/leftovers", "", nil, &all)
	if len(all.Items) != 5 {
		t.Fatalf("items = %d", len(all.Items))
	}
	// The agent deletes a file by itself.
	plugin.SetLeftovers(leftoverFixture(time.Now())[1:])
	apiJSON(t, c, http.MethodGet, e.url+"/api/leftovers/pc/tidy?session=s1", "", nil, nil)
	all = hub.LeftoverReport{}
	apiJSON(t, c, http.MethodGet, e.url+"/api/leftovers", "", nil, &all)
	if len(all.Items) != 4 {
		t.Fatalf("after the review's end = %d items, want 4", len(all.Items))
	}
}
