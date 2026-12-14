package subagents_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/subagents"
)

// settingsPlugin answers the settings routes of the subagent-routes
// plugin: the body it is given comes back inside {"echo": ...}, and the
// name "bad" is refused with a 400 like the real plugin does.
type settingsPlugin struct {
	mu    sync.Mutex
	calls []string
	bodys []string
}

func (p *settingsPlugin) Request(_ context.Context, method, path string, body []byte) (*http.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, method+" "+path)
	p.bodys = append(p.bodys, string(body))
	rec := httptest.NewRecorder()
	if strings.Contains(string(body), `"bad"`) {
		rec.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(rec, `{"error":"bad_name","message":"A route name is letters and dashes"}`)
		return rec.Result(), nil
	}
	_, _ = io.WriteString(rec, `{"routes":[],"profiles":[]}`)
	return rec.Result(), nil
}

func newSettings() (*subagents.Service, *settingsPlugin) {
	p := &settingsPlugin{}
	return subagents.New(subagents.Options{Access: access{},
		Requesters: map[string]device.Requester{backendMain: p, bare: missing{}}}), p
}

func TestModelSettingsForwards(t *testing.T) {
	t.Parallel()
	svc, p := newSettings()
	ctx := context.Background()
	for _, c := range []struct{ method, path, want string }{
		{http.MethodGet, "", "GET " + subagents.PluginBase + "/settings"},
		{http.MethodPost, "/routes", "POST " + subagents.PluginBase + "/routes"},
		{http.MethodPut, "/routes/a b", "PUT " + subagents.PluginBase + "/routes/a%20b"},
		{http.MethodDelete, "/profiles/p_1", "DELETE " + subagents.PluginBase + "/profiles/p_1"},
	} {
		out, err := svc.ModelSettings(ctx, alice, backendMain, c.method, c.path, []byte(`{"name":"x"}`))
		if err != nil || string(out) != `{"routes":[],"profiles":[]}` {
			t.Fatalf("%s %s = %s, %v", c.method, c.path, out, err)
		}
		if got := p.calls[len(p.calls)-1]; got != c.want {
			t.Fatalf("path = %q, want %q", got, c.want)
		}
	}
}

func TestModelSettingsErrors(t *testing.T) {
	t.Parallel()
	svc, p := newSettings()
	ctx := context.Background()
	_, err := svc.ModelSettings(ctx, alice, backendMain, http.MethodPost, "/routes", []byte(`{"name":"bad"}`))
	var se *hub.ModelSettingsError
	if !errors.As(err, &se) || se.Status != http.StatusBadRequest || se.Code != "bad_name" || se.Message != "A route name is letters and dashes" {
		t.Fatalf("plugin refusal = %#v", err)
	}
	if _, err := svc.ModelSettings(ctx, "mallory", backendMain, http.MethodGet, "", nil); !errors.Is(err, hub.ErrForbidden) {
		t.Fatalf("other user: %v", err)
	}
	if len(p.calls) != 1 {
		t.Fatalf("a refused user reached the plugin: %v", p.calls)
	}
	if _, err := svc.ModelSettings(ctx, alice, bare, http.MethodGet, "", nil); !errors.Is(err, hub.ErrNoSubagentRoutes) {
		t.Fatalf("no plugin: %v", err)
	}
}
