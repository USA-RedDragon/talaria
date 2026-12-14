package web_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/claude"
	"github.com/USA-RedDragon/talaria/hub/internal/claude/claudetest"
	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/models"
	"github.com/USA-RedDragon/talaria/hub/internal/models/modelstest"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

// profilesEnv is a hub with two backends, each with its own routes and
// profiles: alice uses pc and is no models admin; bob uses home and is its
// models admin.
//
// PROFILES_SHOTS leaves out the deployment profile, as the mockup has none.
func profilesEnv(t *testing.T) (*hubEnv, map[string]*fakePlugin) {
	t.Helper()
	return profilesEnvWith(t, fakeOpts{})
}

// profilesEnvWith is profilesEnv with every backend's plugin built from o
// (its deployment flag is set here).
func profilesEnvWith(t *testing.T, o fakeOpts) (*hubEnv, map[string]*fakePlugin) {
	t.Helper()
	o.deployment = os.Getenv("PROFILES_SHOTS") == ""
	deployment := o.deployment
	plugins := map[string]*fakePlugin{"pc": newFakePlugin(o), backendHome: newFakePlugin(o)}
	_ = deployment
	var e *hubEnv
	var lk sync.RWMutex
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		cfg.Models.Admins = []string{bobHome}
		rs := map[string]device.Requester{}
		for _, b := range cfg.Backends {
			rs[b.ID] = gateway.NewDialer(gateway.Credentials{BaseURL: b.URL, Provider: providerBasic, Username: clientID, Password: "pw"})
		}
		opts.Models = models.New(models.Options{Access: lateAccess{&e, &lk}, Backends: cfg.Backends,
			Requesters: map[string]device.Requester{"pc": modelstest.New(), backendHome: modelstest.New()}})
		opts.Claude = claude.New(claude.Options{Access: lateAccess{&e, &lk}, Requesters: rs})
		svc := fakePlugins(lateAccess{&e, &lk}, plugins)
		opts.ModelSettings, opts.Subagents = svc, svc
	})
	yes := true
	cg := claudetest.NewChatGPT(e.gw)
	cg.Lock()
	cg.Model, cg.Provider = modSonnet, provClaude
	cg.Rows = []claude.ProviderRow{
		{Slug: provClaude, Name: "Claude pool", Authenticated: &yes, Models: []string{modHaiku, modSonnet, modOpus, modFable}},
	}
	// The mockup's other Claude connections.
	for _, n := range []string{"credits", "caam", "ja2000aag", "jaam", "jamaag"} {
		name := "Claude API (" + n + ")"
		if n == "credits" {
			name = "Claude API credits"
		}
		cg.Rows = append(cg.Rows, claude.ProviderRow{Slug: "claude-api-" + n, Name: name, Authenticated: &yes, Models: []string{modHaiku, modSonnet, modOpus, modFable}})
	}
	cg.Rows = append(cg.Rows, []claude.ProviderRow{
		{Slug: provDeep, Name: "DeepInfra", Authenticated: &yes, Models: []string{"Kimi K3.1 Pro", modKimi, modFlash}},
		{Slug: provCustom, Name: "Custom endpoint", Authenticated: &yes, Models: []string{modQwen}},
	}...)
	cg.Unlock()
	return e, plugins
}

func runProfiles(t *testing.T, e *hubEnv, role string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bin := chromePath(t)
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "profiles", "run.js"), bin, e.url, t.TempDir(), role)
	if shots := os.Getenv("PROFILES_SHOTS"); shots != "" {
		cmd.Env = append(os.Environ(), "PROFILES_SHOTS="+shots)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", role, err, out)
	}
}

func settingsOf(t *testing.T, h map[string]*fakePlugin, backend string) (routes, profiles []map[string]any) {
	t.Helper()
	return h[backend].doc()
}

func names(list []map[string]any) string {
	out := make([]string, 0, len(list))
	for _, m := range list {
		s, _ := m["name"].(string)
		out = append(out, s)
	}
	return strings.Join(out, ",")
}

// A models admin of a backend sees Settings > Subagent routes and
// Profiles: she edits a route's description and saves it, adds a route and
// deletes it, and makes, ticks, duplicates and deletes a profile.
func TestProfilesAdminChrome(t *testing.T) {
	t.Parallel()
	e, h := profilesEnv(t)
	e.is.as("sub-bob", userBob, "family")
	runProfiles(t, e, "admin")
	routes, profiles := settingsOf(t, h, backendHome)
	if got := names(routes); got != "haiku,flash,kimi,sonnet,opus,fable" {
		t.Fatalf("routes after the run = %s", got)
	}
	if d, _ := routes[0]["description"].(string); !strings.Contains(d, "Edited in the browser.") || num(routes[0]["description_at"]) <= 3 {
		t.Fatalf("haiku = %v", routes[0])
	}
	var mine, security map[string]any
	for _, p := range profiles {
		switch p["name"] {
		case "Night shift":
			mine = p
		case "Security work":
			security = p
		}
	}
	// Standing-rule extraction is the profile's rule_extractor_routes: a route name, or unset for the instance default.
	if set, _ := mine["settings"].(map[string]any); strings.Join(toStrings(set["rule_extractor_routes"]), ",") != routeHaiku {
		t.Fatalf("Night shift settings = %v", mine["settings"])
	}
	if set, _ := security["settings"].(map[string]any); set["rule_extractor_routes"] != nil {
		t.Fatalf("Default for rule extraction was not saved as unset: %v", security["settings"])
	}
	// A route made in the browser is sent with the picked model's label as its title.
	posted := false
	for _, c := range h[backendHome].allCalls() {
		if body, ok := strings.CutPrefix(c, "POST /routes "); ok {
			var in map[string]any
			if err := json.Unmarshal([]byte(body), &in); err != nil || in["title"] == nil || in["title"] == "" {
				t.Fatalf("new route body = %s", body)
			}
			posted = true
		}
	}
	if !posted {
		t.Fatal("no route was created")
	}
	if mine == nil || names(profiles) != wantProfiles("Night shift") {
		t.Fatalf("profiles = %s", names(profiles))
	}
	m, _ := mine["match"].(map[string]any)
	if got := strings.Join(toStrings(m["providers"]), ","); got != provClaude {
		t.Fatalf("providers = %v (a ticked provider is saved as the provider id)", m)
	}
	if got := strings.Join(toStrings(m["models"]), ","); got != provDeep+"/"+modKimi {
		t.Fatalf("models = %v (a single model is saved as provider/model)", m)
	}
	// Nothing reached the other backend.
	if _, p := settingsOf(t, h, "pc"); names(p) != wantProfiles() {
		t.Fatalf("pc profiles = %s", names(p))
	}
}

func toStrings(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, x := range list {
		s, _ := x.(string)
		out = append(out, s)
	}
	return out
}

// Anyone with a backend has Profiles, and none of the Subagent routes tab;
// the hub refuses a route change from them.
func TestProfilesUserChrome(t *testing.T) {
	t.Parallel()
	e, h := profilesEnv(t)
	e.is.as("sub-alice", userAlice)
	runProfiles(t, e, "user")
	routes, profiles := settingsOf(t, h, "pc")
	if len(routes) != 6 || routes[0]["description"] != descHaiku {
		t.Fatalf("a non-admin changed the routes: %v", routes[0])
	}
	if names(profiles) != wantProfiles("Mine") {
		t.Fatalf("profiles = %s", names(profiles))
	}
	for _, c := range h["pc"].allCalls() {
		if strings.Contains(c, " routes") || strings.Contains(c, " /routes") {
			t.Fatalf("a route change reached Hermes: %s", c)
		}
	}
}

// wantProfiles is the plugin's profile order after the run: the
// deployment's, the store's (Security work, then the new ones), Default.
func wantProfiles(made ...string) string {
	out := []string{}
	if os.Getenv("PROFILES_SHOTS") == "" {
		out = append(out, "Open models")
	}
	out = append(append(append(out, nameSec), made...), nameDefault)
	return strings.Join(out, ",")
}
