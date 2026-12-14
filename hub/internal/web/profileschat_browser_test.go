package web_test

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/agentcfg"
	"github.com/USA-RedDragon/talaria/hub/internal/agentcfg/agentcfgtest"
	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

// Model profiles in the chat (mockup v9 screens 5a, 5b, 5c and the new
// chat): testdata/profileschat/run.js drives the real page in Chrome. MODE
// picks what the backend has:
//   - old: a plugin without profiles; the strip and the sheet are today's.
//   - one: profiles with only Default; the strip is unchanged, the sheet
//     gains Helpers, Subagent routes and Route descriptions.
//   - two: Default and Security work; the Profile picker, the "Changed for
//     this chat" lines, the select's second group, the sheet's switches and
//     wording, and the new chat's Profile picker.
//   - nonadmin: two, seen by a user who is not the agent's admin; they reword a
//     route for their own chat.
//
// PROFILE_SHOTS, when set to a folder, saves screenshots of the screens.
func TestProfilesOldPluginChrome(t *testing.T)   { t.Parallel(); profilesRun(t, modeOld) }
func TestProfilesOnlyDefaultChrome(t *testing.T) { t.Parallel(); profilesRun(t, modeOne) }
func TestProfilesTwoChrome(t *testing.T)         { t.Parallel(); profilesRun(t, modeTwo) }
func TestProfilesNonAdminChrome(t *testing.T)    { t.Parallel(); profilesRun(t, modeNonAdmin) }

func profilesRun(t *testing.T, mode string) {
	t.Helper()
	bin := chromePath(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	plugin := newFakePlugin(fakeOpts{old: mode == modeOld, onlyDefault: mode == modeOne})
	var admins []string
	if mode == modeNonAdmin {
		admins = []string{userBob + "=pc"}
	}
	pc := agentcfgtest.New()
	var e *hubEnv
	var lk, mu sync.RWMutex
	mu.Lock()
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		cfg.Agent.Admins = admins
		cfg.UI.DefaultBackends = []string{userAlice + "=pc"}
		opts.Agent = agentcfg.New(agentcfg.Options{Access: lockedAccess{&mu, lateAccess{&e, &lk}},
			Requesters: map[string]device.Requester{"pc": pc}})
		svc := fakePlugins(lateAccess{&e, &lk}, map[string]*fakePlugin{"pc": plugin})
		opts.Subagents, opts.ModelSettings = svc, svc
	})
	mu.Unlock()
	// The plugin reads a chat's main model from its session row.
	plugin.main = func(sid string) (string, string) {
		if s, ok := e.gw.Session(sid); ok {
			return s.Provider, s.Model
		}
		return "", ""
	}
	// The mockup's connections and models.
	e.gw.Providers = mockProviders()
	e.gw.AddSession(&gatewaytest.Session{ID: "s1", Title: "Auth bypass notes", Live: true, StartedAt: 100,
		Model: modKimi, Provider: provDeep, Effort: "xhigh",
		Messages: []map[string]any{{kRole: roleUser, kText: "Summarise the findings so far, then have a subagent re-check the token handling."},
			{kRole: roleAssistant, kText: "Three issues so far: a missing token check, a verbose error page, and an old admin route."}}})
	hubH := e.ui.Handler()
	e.front.to(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The models of a chat that does not exist yet, which a hub with the
		// Claude plugin lists, for the page chat before its first message.
		if r.URL.Path == "/api/backends/pc/models" {
			w.Header().Set("Content-Type", "application/json")
			ps := make([]hub.ModelProvider, 0, 3)
			for _, p := range mockProviders() {
				mp := hub.ModelProvider{ID: p.Slug, Name: p.Name}
				for _, m := range p.Models {
					mp.Models = append(mp.Models, hub.ModelChoice{ID: m, Reasoning: true})
				}
				ps = append(ps, mp)
			}
			_ = json.NewEncoder(w).Encode(hub.NewChatModels{Models: hub.Models{Provider: provClaude, Model: modSonnet, Providers: ps}})
			return
		}
		hubH.ServeHTTP(w, r)
	}))
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "profileschat", "run.js"), bin, e.url, t.TempDir(), mode)
	cmd.Env = append(os.Environ(), "PROFILE_SHOTS="+os.Getenv("PROFILE_SHOTS"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	puts := plugin.allPuts()
	want := map[string][]string{
		modeTwo: {`s1 {"route_auto":{"haiku":false}}`, `s1 {"route_auto":{"haiku":null}}`,
			`s1 {"route_descriptions":{"haiku":"` + reword + `"}}`, `s1 {"route_descriptions":{"haiku":null}}`,
			`s1 {"auxiliary":{"approval":{"provider":"deepinfra","model":"Kimi K3"},"compression":{"provider":"deepinfra","model":"Kimi K3"},"goal_judge":{"provider":"deepinfra","model":"Kimi K3"},"title_generation":{"provider":"deepinfra","model":"Kimi K3"}}}`,
			`s1 {"auxiliary":{"approval":null,"compression":null,"goal_judge":null,"title_generation":null}}`,
			`s1 {"choice":"auto"}`, `s1 {"choice":"kimi"}`, `s1 {"profile":"default"}`, `s1 {"profile":"` + secID + `"}`},
		modeNonAdmin: {`s1 {"route_descriptions":{"haiku":"` + reword + `"}}`},
	}[mode]
	for _, w := range want {
		if !slices.Contains(puts, w) {
			t.Errorf("the plugin never got %s; got %v", w, puts)
		}
	}
	if (mode == modeOld || mode == modeOne) && len(puts) > 0 {
		t.Errorf("the page changed something: %v", puts)
	}
	if mode == modeTwo {
		s, _ := e.gw.Session("s1")
		if s.Model != modKimi || s.Effort != effHigh {
			t.Errorf("after picking Security work again the chat runs %s/%s, want Kimi K3/high", s.Model, s.Effort)
		}
		var newChat string
		for _, p := range puts {
			if !strings.HasPrefix(p, "s1 ") {
				newChat = p
			}
		}
		if !strings.HasSuffix(newChat, ` {"profile":"default"}`) {
			t.Errorf("the new chat's profile was not set: %v", puts)
		}
	}
	if !strings.Contains(string(out), "ok") {
		t.Fatalf("no result:\n%s", out)
	}
}

// The backends testdata/profileschat/run.js runs against.
const (
	modeOld      = "old"
	modeOne      = "one"
	modeTwo      = "two"
	modeNonAdmin = "nonadmin"
)

// reword is the chat's own wording of haiku in testdata/profileschat/run.js.
const reword = "Claude Haiku 5.5. Bulk reading and searches only; hand anything with judgment to a stronger route."

// mockProviders are the mockup's connections: Claude pool, DeepInfra and
// Custom endpoint, with their models.
func mockProviders() []gateway.ModelProvider {
	yes := true
	caps := func(ms ...string) map[string]gateway.ModelCapabilities {
		out := map[string]gateway.ModelCapabilities{}
		for _, m := range ms {
			out[m] = gateway.ModelCapabilities{Reasoning: true}
		}
		return out
	}
	return []gateway.ModelProvider{
		{Slug: provClaude, Name: "Claude pool", Authenticated: &yes, Models: []string{modHaiku, modSonnet, modOpus, modFable},
			Capabilities: caps(modHaiku, modSonnet, modOpus, modFable)},
		{Slug: provDeep, Name: "DeepInfra", Authenticated: &yes, Models: []string{"Kimi K3.1 Pro", modKimi, modFlash},
			Capabilities: caps("Kimi K3.1 Pro", modKimi, modFlash)},
		{Slug: provCustom, Name: "Custom endpoint", Authenticated: &yes, Models: []string{modQwen}, Capabilities: caps(modQwen)},
	}
}
