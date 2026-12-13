package web_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/memory"
	"github.com/USA-RedDragon/talaria/hub/internal/memory/memorytest"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

const (
	fieldContent = "content"
)

// lateAccess reads a hub env that a test assigns after the hub is serving. mu orders the test's
// assignment (setPublished) before the reads of the hub's own goroutines: the race detector does not
// see a socket as a happens-before edge between the test and a request handler. Each test owns its mu.
type lateAccess struct {
	e  **hubEnv
	mu *sync.RWMutex
}

func (l lateAccess) env() *hubEnv {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return *l.e
}

func (l lateAccess) Allowed(ctx context.Context, user, backendID string) error {
	return l.env().svc.Allowed(ctx, user, backendID)
}

func (l lateAccess) Backends(ctx context.Context, user string) ([]hub.Backend, error) {
	return l.env().svc.Backends(ctx, user)
}

// setPublished assigns the env the hub's goroutines read through lateAccess.
func setPublished(p **hubEnv, mu *sync.RWMutex, v *hubEnv) {
	mu.Lock()
	defer mu.Unlock()
	*p = v
}

type setupFn = func(*testing.T, func(*config.Config, *web.Options, *store.Store)) *hubEnv

// setupInto is p = setup(t, fn) with the assignment ordered for lateAccess.
func setupInto(p **hubEnv, mu *sync.RWMutex, setup setupFn, t *testing.T, fn func(*config.Config, *web.Options, *store.Store)) {
	t.Helper()
	setPublished(p, mu, setup(t, fn))
}

// setupIntoService is p = setupService(t, fn, nil) likewise.
func setupIntoService(p **hubEnv, mu *sync.RWMutex, t *testing.T, fn func(*config.Config, *web.Options, *store.Store), sfn func(*service.Options)) {
	t.Helper()
	setPublished(p, mu, setupService(t, fn, sfn))
}

type memoryEnv struct {
	*hubEnv
	pc, home *memorytest.Plugin
}

// setupMemory gives backend pc (alice's) notes and backend home (the
// family group's, so bob's) notes.
func setupMemory(t *testing.T) *memoryEnv {
	t.Helper()
	notes := func(entry string) hub.Notes {
		return hub.Notes{Targets: map[string]hub.NoteStore{
			hub.TargetMemory: {File: "/data/memories/MEMORY.md", Limit: 2200, Enabled: true, Entries: []string{entry}},
			hub.TargetUser:   {File: "/data/memories/USER.md", Limit: 1375, Enabled: true},
		}, Pending: []hub.PendingNote{{ID: "p1", Target: hub.TargetMemory, Changes: []hub.NoteChange{{Action: "add", Content: "<img src=x onerror=alert(1)>"}}}}}
	}
	pc, home := memorytest.NewPlugin(notes("alice's note")), memorytest.NewPlugin(notes("bob's note"))
	t.Cleanup(pc.Close)
	t.Cleanup(home.Close)
	var e *hubEnv
	var lk sync.RWMutex
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		if err := cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		m, err := memory.New(memory.Options{Access: lateAccess{&e, &lk}, Backends: cfg.Backends,
			Requesters: map[string]device.Requester{"pc": pc, backendHome: home}})
		if err != nil {
			t.Fatal(err)
		}
		opts.Memory = m
	})
	return &memoryEnv{hubEnv: e, pc: pc, home: home}
}

func TestMemoryAPI(t *testing.T) {
	t.Parallel()
	e := setupMemory(t)
	c := client(t)
	m := login(t, e.hubEnv, c)
	_, body := get(t, c, e.url+"/api/me")
	if !strings.Contains(body, `"memory":true`) {
		t.Fatalf("me = %s", body)
	}
	var bs []hub.MemoryBackend
	if code := apiJSON(t, c, http.MethodGet, e.url+"/api/memory", m.CSRF, nil, &bs); code != http.StatusOK || len(bs) != 1 ||
		bs[0].ID != "pc" || bs[0].Pending != 1 || !bs[0].Notes {
		t.Fatalf("alice memory = %d %+v", code, bs)
	}
	var n hub.Notes
	if code := apiJSON(t, c, http.MethodGet, e.url+"/api/memory/pc/notes", "", nil, &n); code != http.StatusOK ||
		n.Targets[hub.TargetMemory].Entries[0] != "alice's note" || n.Pending[0].Changes[0].Content != "<img src=x onerror=alert(1)>" {
		t.Fatalf("notes = %d %+v", code, n)
	}
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/memory/pc/notes/memory/add", m.CSRF, map[string]string{fieldContent: "Short answers."}, &n); code != http.StatusOK ||
		len(n.Targets[hub.TargetMemory].Entries) != 2 {
		t.Fatalf("add = %d %+v", code, n)
	}
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/memory/pc/pending/p1/approve", m.CSRF, map[string]string{}, &n); code != http.StatusOK || len(n.Pending) != 0 {
		t.Fatalf("approve = %d %+v", code, n)
	}
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/memory/pc/approval", m.CSRF, map[string]bool{keyEnabled: true}, &n); code != http.StatusOK || !n.Approval {
		t.Fatalf("approval = %d %+v", code, n)
	}
	var errm map[string]any
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/memory/pc/approval", m.CSRF, map[string]string{}, &errm); code != http.StatusBadRequest {
		t.Fatalf("approval without enabled = %d", code)
	}
}

func TestProjectMemoryAPI(t *testing.T) {
	t.Parallel()
	e := setupMemory(t)
	const demo = "github.com-alice-demo"
	e.pc.AddProject(hub.Project{ID: demo, Identity: "github.com/alice/demo", Kind: hub.ProjectRemote, Name: "demo",
		Aliases: []string{"git.example.com/alice/demo"}, Folders: []hub.SeenFolder{{DeviceID: "d1", Device: "laptop", Dir: "/home/alice/src/demo"}}}, "Run make check.")
	c := client(t)
	m := login(t, e.hubEnv, c)
	var ps []hub.Project
	if code := apiJSON(t, c, http.MethodGet, e.url+"/api/memory/pc/projects", "", nil, &ps); code != http.StatusOK || len(ps) != 1 ||
		ps[0].ID != demo || ps[0].Aliases[0] != "git.example.com/alice/demo" || ps[0].Folders[0].Dir != "/home/alice/src/demo" {
		t.Fatalf("projects = %d %+v", code, ps)
	}
	var pn hub.ProjectNotes
	if code := apiJSON(t, c, http.MethodGet, e.url+"/api/memory/pc/projects/"+demo+"/notes", "", nil, &pn); code != http.StatusOK ||
		pn.Project.Identity != "github.com/alice/demo" || pn.Targets[hub.TargetMemory].Entries[0] != "Run make check." {
		t.Fatalf("project notes = %d %+v", code, pn)
	}
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/memory/pc/projects/"+demo+"/notes/memory/add", m.CSRF, map[string]string{fieldContent: "Use Go 1.26."}, &pn); code != http.StatusOK ||
		len(pn.Targets[hub.TargetMemory].Entries) != 2 || pn.Project.Count != 2 {
		t.Fatalf("add = %d %+v", code, pn)
	}
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/memory/pc/projects/"+demo+"/notes/memory/replace", m.CSRF,
		map[string]any{fieldContent: "One.", "base": pn.Targets[hub.TargetMemory].Entries}, &pn); code != http.StatusOK ||
		len(pn.Targets[hub.TargetMemory].Entries) != 1 {
		t.Fatalf("replace = %d %+v", code, pn)
	}
	var errm map[string]any
	before := len(e.pc.Requests())
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/memory/pc/projects/"+demo+"/notes/user/add", m.CSRF, map[string]string{fieldContent: "x"}, &errm); code != http.StatusNotFound {
		t.Fatalf("add to a project's USER.md = %d", code)
	}
	if after := len(e.pc.Requests()); after != before {
		t.Fatalf("a USER.md change reached Hermes: %d requests", after-before)
	}
	if code := apiJSON(t, c, http.MethodGet, e.url+"/api/memory/pc/projects/github.com-bob-other/notes", "", nil, &errm); code != http.StatusNotFound || errm["error"] != "no such project" {
		t.Fatalf("unknown project = %d %v", code, errm)
	}
	e.pc.NoProjects = true
	if code := apiJSON(t, c, http.MethodGet, e.url+"/api/memory/pc/projects", "", nil, &errm); code != http.StatusNotFound || errm["error"] != "This backend has no such memory" {
		t.Fatalf("projects without the plugin = %d %v", code, errm)
	}
}

const (
	demoIdentity = "github.com/alice/demo"
	skillLayout  = "demo-layout"
)

func TestProjectSkillsAPI(t *testing.T) {
	t.Parallel()
	e := setupMemory(t)
	const demo = "github.com-alice-demo"
	e.pc.AddProject(hub.Project{ID: demo, Identity: demoIdentity, Kind: hub.ProjectRemote, Name: "demo", Skills: 2})
	e.pc.AddProjectSkill(demo, hub.ProjectSkillDoc{ProjectSkill: hub.ProjectSkill{Name: skillLayout, Path: skillLayout, Description: "Use when changing demo's layout.", Enabled: true}, Content: "# demo-layout\n<img src=x onerror=alert(1)>"})
	e.pc.AddProjectSkill(demo, hub.ProjectSkillDoc{ProjectSkill: hub.ProjectSkill{Name: "demo-release", Path: "ci/demo-release", Description: "Use when releasing demo."}, Content: "# release"})
	c := client(t)
	m := login(t, e.hubEnv, c)
	base := e.url + "/api/memory/pc/projects/" + demo + "/skills"
	var list hub.ProjectSkills
	if code := apiJSON(t, c, http.MethodGet, base, "", nil, &list); code != http.StatusOK || list.Project.Identity != demoIdentity ||
		len(list.Skills) != 2 || list.Skills[0].Name != skillLayout || !list.Skills[0].Enabled || list.Skills[1].Enabled {
		t.Fatalf("skills = %d %+v", code, list)
	}
	var doc hub.ProjectSkillDoc
	if code := apiJSON(t, c, http.MethodGet, base+"/"+skillLayout, "", nil, &doc); code != http.StatusOK || !strings.Contains(doc.Content, "# demo-layout") || doc.Files == nil {
		t.Fatalf("skill = %d %+v", code, doc)
	}
	var errm map[string]any
	for _, name := range []string{"missing", "..", "a%2Fb", "%2e%2e"} {
		if code := apiJSON(t, c, http.MethodGet, base+"/"+name, "", nil, &errm); code != http.StatusNotFound {
			t.Errorf("skill %q = %d", name, code)
		}
	}
	if code, _, _ := call(t, c, http.MethodDelete, base+"/"+skillLayout, "", nil); code != http.StatusForbidden {
		t.Fatalf("delete without CSRF = %d", code)
	}
	code, _, text := call(t, c, http.MethodDelete, base+"/"+skillLayout, m.CSRF, nil)
	list = hub.ProjectSkills{}
	if err := json.Unmarshal([]byte(text), &list); err != nil || code != http.StatusOK || len(list.Skills) != 1 || list.Skills[0].Name != "demo-release" {
		t.Fatalf("delete = %d %s", code, text)
	}
	if code, _, _ := call(t, c, http.MethodDelete, base+"/"+skillLayout, m.CSRF, nil); code != http.StatusNotFound {
		t.Fatalf("delete again = %d", code)
	}
	if code := apiJSON(t, c, http.MethodGet, e.url+"/api/memory/pc/projects/github.com-bob-other/skills", "", nil, &errm); code != http.StatusNotFound {
		t.Fatalf("skills of an unknown project = %d", code)
	}
	e.pc.NoProjects = true
	if code := apiJSON(t, c, http.MethodGet, base, "", nil, &errm); code != http.StatusNotFound || errm["error"] != "This backend has no such memory" {
		t.Fatalf("skills without the plugin = %d %v", code, errm)
	}
}

func TestMemoryAccess(t *testing.T) {
	t.Parallel()
	e := setupMemory(t)
	c := client(t)
	e.is.as("sub-bob", userBob, "family")
	m := login(t, e.hubEnv, c)
	var bs []hub.MemoryBackend
	if code := apiJSON(t, c, http.MethodGet, e.url+"/api/memory", "", nil, &bs); code != http.StatusOK || len(bs) != 1 || bs[0].ID != backendHome {
		t.Fatalf("bob memory = %d %+v", code, bs)
	}
	before := len(e.pc.Requests())
	var errm map[string]any
	for _, r := range []struct{ method, path string }{
		{http.MethodGet, "/api/memory/pc/notes"},
		{http.MethodPost, "/api/memory/pc/notes/memory/add"},
		{http.MethodPost, "/api/memory/pc/notes/user/replace"},
		{http.MethodPost, "/api/memory/pc/pending/p1/approve"},
		{http.MethodPost, "/api/memory/pc/approval"},
		{http.MethodGet, "/api/memory/pc/projects"},
		{http.MethodGet, "/api/memory/pc/projects/github.com-alice-demo/notes"},
		{http.MethodPost, "/api/memory/pc/projects/github.com-alice-demo/notes/memory/add"},
		{http.MethodGet, "/api/memory/pc/projects/github.com-alice-demo/skills"},
		{http.MethodGet, "/api/memory/pc/projects/github.com-alice-demo/skills/" + skillLayout},
		{http.MethodDelete, "/api/memory/pc/projects/github.com-alice-demo/skills/" + skillLayout},
	} {
		body := map[string]any{fieldContent: "x", keyEnabled: true}
		if r.method == http.MethodDelete {
			body = nil
		}
		if code, _, _ := call(t, c, r.method, e.url+r.path, m.CSRF, body); code != http.StatusForbidden {
			t.Errorf("%s %s = %d", r.method, r.path, code)
		}
	}
	if after := len(e.pc.Requests()); after != before {
		t.Fatalf("alice's Hermes got %d requests from bob", after-before)
	}
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/memory/home/notes/memory/add", "", map[string]string{fieldContent: "x"}, &errm); code != http.StatusForbidden {
		t.Fatalf("add without CSRF = %d", code)
	}
	for _, r := range e.home.Requests() {
		if strings.Contains(r.Path, "/add") {
			t.Fatalf("a refused add reached Hermes: %+v", r)
		}
	}
}
