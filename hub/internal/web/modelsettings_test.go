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
	"github.com/USA-RedDragon/talaria/hub/internal/models"
	"github.com/USA-RedDragon/talaria/hub/internal/models/modelstest"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

const (
	bobHome        = "bob=home"
	pathRouteHaiku = "/routes/" + routeHaiku
	pathProfile1   = "/profiles/p_1"
)

const settingsDoc = `{"routes":[{"name":"haiku"}],"profiles":[]}`

// fakeSettings records every call it gets and answers settingsDoc; a body
// naming "bad" is refused the way the plugin does.
type fakeSettings struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeSettings) ModelSettings(_ context.Context, user, backendID, method, path string, body []byte) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if (backendID != "pc" || user != userAlice) && (backendID != backendHome || user != userBob) {
		return nil, hub.ErrForbidden
	}
	f.calls = append(f.calls, user+" "+backendID+" "+method+" "+path)
	if strings.Contains(string(body), `"bad"`) {
		return nil, &hub.ModelSettingsError{Status: http.StatusBadRequest, Code: "bad_name", Message: "Name is not allowed"}
	}
	return json.RawMessage(settingsDoc), nil
}

func (f *fakeSettings) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// setupSettings: alice uses pc, bob uses home and administers it.
func setupSettings(t *testing.T) (*hubEnv, *fakeSettings) {
	t.Helper()
	fs := &fakeSettings{}
	var e *hubEnv
	var lk sync.RWMutex
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		cfg.Models.Admins = []string{bobHome}
		opts.Models = models.New(models.Options{Access: lateAccess{&e, &lk}, Backends: cfg.Backends,
			Requesters: map[string]device.Requester{"pc": modelstest.New(), backendHome: modelstest.New()}})
		opts.ModelSettings = fs
	})
	return e, fs
}

func TestModelSettingsAdminChangesRoutes(t *testing.T) {
	t.Parallel()
	e, fs := setupSettings(t)
	bob := client(t)
	e.is.as("sub-bob", userBob, "family")
	m := login(t, e, bob)
	base := e.url + "/api/backends/home"
	if code, _, body := call(t, bob, http.MethodGet, base+"/model-settings", "", nil); code != http.StatusOK || body != settingsDoc+"\n" {
		t.Fatalf("GET model-settings = %d %s", code, body)
	}
	for _, r := range []struct{ method, path, want string }{
		{http.MethodPost, "/routes", "POST /routes"},
		{http.MethodPut, pathRouteHaiku, "PUT " + pathRouteHaiku},
		{http.MethodDelete, pathRouteHaiku, "DELETE " + pathRouteHaiku},
	} {
		if code, _, body := call(t, bob, r.method, base+r.path, m.CSRF, map[string]string{fieldName: routeHaiku}); code != http.StatusOK {
			t.Fatalf("admin %s %s = %d %s", r.method, r.path, code, body)
		}
		got := fs.seen()
		if last := got[len(got)-1]; last != "bob home "+r.want {
			t.Fatalf("forwarded %q, want %q", last, r.want)
		}
	}
	if code, out, _ := call(t, bob, http.MethodPost, base+"/routes", m.CSRF, map[string]string{fieldName: "bad"}); code != http.StatusBadRequest || out["error"] != "Name is not allowed" || out["code"] != "bad_name" {
		t.Fatalf("plugin refusal = %d %v", code, out)
	}
}

func TestModelSettingsNonAdminIsRefusedRoutesNotProfiles(t *testing.T) {
	t.Parallel()
	e, fs := setupSettings(t)
	alice := client(t)
	e.is.as("sub-alice", userAlice)
	m := login(t, e, alice)
	base := e.url + "/api/backends/pc"
	if code, _, body := call(t, alice, http.MethodGet, base+"/model-settings", "", nil); code != http.StatusOK {
		t.Fatalf("alice reads settings: %d %s", code, body)
	}
	for _, r := range []struct{ method, path string }{
		{http.MethodPost, "/routes"}, {http.MethodPut, pathRouteHaiku}, {http.MethodDelete, pathRouteHaiku},
	} {
		if code, out, _ := call(t, alice, r.method, base+r.path, m.CSRF, map[string]string{fieldName: "x"}); code != http.StatusForbidden || out["error"] != "Only an admin may change subagent routes" {
			t.Fatalf("alice %s %s = %d %v", r.method, r.path, code, out)
		}
	}
	for _, c := range fs.seen() {
		if strings.Contains(c, "/routes") {
			t.Fatalf("a refused route change reached Hermes: %s", c)
		}
	}
	for _, r := range []struct{ method, path, want string }{
		{http.MethodPost, "/profiles", "POST /profiles"},
		{http.MethodPut, pathProfile1, "PUT " + pathProfile1},
		{http.MethodDelete, pathProfile1, "DELETE " + pathProfile1},
	} {
		if code, _, body := call(t, alice, r.method, base+r.path, m.CSRF, map[string]string{fieldName: "Mine"}); code != http.StatusOK {
			t.Fatalf("alice %s %s = %d %s", r.method, r.path, code, body)
		}
		got := fs.seen()
		if last := got[len(got)-1]; last != "alice pc "+r.want {
			t.Fatalf("forwarded %q, want %q", last, r.want)
		}
	}
}

func TestModelSettingsBackendNotAllowed(t *testing.T) {
	t.Parallel()
	e, fs := setupSettings(t)
	alice := client(t)
	e.is.as("sub-alice", userAlice)
	m := login(t, e, alice)
	base := e.url + "/api/backends/home"
	for _, r := range []struct{ method, path string }{
		{http.MethodGet, "/model-settings"}, {http.MethodPost, "/profiles"}, {http.MethodPut, pathProfile1}, {http.MethodDelete, pathProfile1},
	} {
		if code, _, _ := call(t, alice, r.method, base+r.path, m.CSRF, map[string]string{fieldName: "x"}); code != http.StatusForbidden {
			t.Fatalf("alice %s %s on home = %d, want refused", r.method, r.path, code)
		}
	}
	if code, _, _ := call(t, alice, http.MethodPost, base+"/routes", m.CSRF, map[string]string{fieldName: "x"}); code != http.StatusForbidden {
		t.Fatalf("alice POST routes on home = %d", code)
	}
	for _, c := range fs.seen() {
		if strings.HasPrefix(c, "alice home") {
			t.Fatalf("a refused call reached Hermes: %s", c)
		}
	}
}
