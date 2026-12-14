package subagents_test

import (
	"context"
	"encoding/json"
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

const (
	alice       = "alice"
	backendMain = "main"
	bare        = "bare"
	haiku       = "haiku"
	haikuName   = "Haiku 5.5"
	kimi        = "kimi"
)

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

type access struct{}

func (access) Allowed(_ context.Context, user, id string) error {
	if user == alice && (id == backendMain || id == bare) {
		return nil
	}
	return hub.ErrForbidden
}

// plugin is a fake subagent-routes plugin that keeps one choice per session.
type plugin struct {
	mu      sync.Mutex
	choices map[string]string
	paths   []string
	bodies  []string
}

// profAnswer is the plugin's answer for a chat on a backend with profiles.
const profAnswer = `{"choice":"auto","choices":[{"id":"auto","label":"Auto (model chooses)","line":"The model picks."},
{"id":"kimi","label":"Kimi K3","group":"Every subagent on","line":"Every subagent runs on Kimi K3.","em":"Kimi K3"},
{"id":"sonnet","label":"Sonnet 5.5","group":"Other routes, every subagent on","line":"x","sep":true}],
"choice_profile":"kimi","profile":{"id":"p_1","name":"Security work"},"profiles":[{"id":"default","name":"Default"},{"id":"p_1","name":"Security work"}],
"profile_locked":true,"profile_settings":{"main":{"provider":"deepinfra","model":"moonshotai/Kimi-K3"},"reasoning_effort":"high",
"auxiliary":{"compression":{"provider":"custom","model":"qwen"}},"subagents":"kimi"},
"routes":[{"name":"kimi","title":"Kimi K3","model":"moonshotai/Kimi-K3","provider":"deepinfra","in_profile":true,"auto_profile":false,"auto":true,
"description_profile":"Kimi for real work.","description":"Kimi K3 on DeepInfra."}],
"overrides":{"route_auto":{"kimi":true},"route_descriptions":{},"auxiliary":{}}}`

func (p *plugin) Request(_ context.Context, method, path string, body []byte) (*http.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.paths = append(p.paths, method+" "+path)
	rec := httptest.NewRecorder()
	session, ok := strings.CutPrefix(path, subagents.PluginBase+"/sessions/")
	if !ok {
		rec.WriteHeader(http.StatusNotFound)
		return rec.Result(), nil
	}
	if session == "prof" {
		p.bodies = append(p.bodies, string(body))
		if strings.Contains(string(body), `"fenced"`) {
			rec.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(rec, `{"error":"profile_fenced","message":"This chat must stay on Open models."}`)
			return rec.Result(), nil
		}
		_, _ = io.WriteString(rec, profAnswer)
		return rec.Result(), nil
	}
	if method == http.MethodPut {
		var b struct {
			Choice string `json:"choice"`
		}
		_ = json.Unmarshal(body, &b)
		if b.Choice != hub.SubagentsAuto && b.Choice != haiku {
			rec.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(rec, `{"error":"bad_choice"}`)
			return rec.Result(), nil
		}
		p.choices[session] = b.Choice
	}
	choice := p.choices[session]
	if choice == "" {
		choice = hub.SubagentsAuto
	}
	err := json.NewEncoder(rec).Encode(hub.Subagents{Choice: choice, Choices: []hub.SubagentChoice{
		{ID: hub.SubagentsAuto, Label: "Auto (model chooses)", Line: "The model picks."},
		{ID: haiku, Label: haikuName, Group: "Every subagent on", Line: "Every subagent runs on " + haikuName + ".", Em: haikuName},
	}})
	return rec.Result(), err
}

// missing is a Hermes without the plugin.
type missing struct{}

func (missing) Request(context.Context, string, string, []byte) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rec.WriteHeader(http.StatusNotFound)
	return rec.Result(), nil
}

func newService() (*subagents.Service, *plugin) {
	p := &plugin{choices: map[string]string{}}
	return subagents.New(subagents.Options{Access: access{},
		Requesters: map[string]device.Requester{backendMain: p, bare: missing{}}}), p
}

func TestChatSubagents(t *testing.T) {
	t.Parallel()
	svc, p := newService()
	ctx := context.Background()
	got, err := svc.ChatSubagents(ctx, alice, backendMain, "s/1")
	if err != nil || got.Choice != hub.SubagentsAuto || len(got.Choices) != 2 {
		t.Fatalf("ChatSubagents = %+v, %v", got, err)
	}
	if p.paths[0] != "GET "+subagents.PluginBase+"/sessions/s%2F1" {
		t.Fatalf("path = %q", p.paths[0])
	}
	got, err = svc.SetChatSubagents(ctx, alice, backendMain, "s/1", haiku)
	if err != nil || got.Choice != haiku {
		t.Fatalf("SetChatSubagents = %+v, %v", got, err)
	}
	if cur, ok := got.Current(); !ok || cur.Label != haikuName {
		t.Fatalf("Current = %+v, %v", cur, ok)
	}
	if _, err := svc.SetChatSubagents(ctx, alice, backendMain, "s/1", "fable"); !errors.Is(err, hub.ErrBadValue) {
		t.Fatalf("bad choice: %v", err)
	}
}

// The profile fields of the plugin's answer reach the page unchanged.
func TestChatSubagentsProfilesPassThrough(t *testing.T) {
	t.Parallel()
	svc, _ := newService()
	got, err := svc.ChatSubagents(context.Background(), alice, backendMain, "prof")
	if err != nil {
		t.Fatal(err)
	}
	b := mustJSON(t, got)
	var want, have map[string]any
	_ = json.Unmarshal([]byte(profAnswer), &want)
	_ = json.Unmarshal(b, &have)
	for _, k := range []string{"choice_profile", "profile", "profiles", "profile_locked", "profile_settings", "routes", "overrides", "choices"} {
		w, h := mustJSON(t, want[k]), mustJSON(t, have[k])
		if string(w) != string(h) {
			t.Errorf("%s = %s, want %s", k, h, w)
		}
	}
}

// An old plugin's answer has none of the profile fields, and the hub adds
// none, so the page shows today's picker.
func TestChatSubagentsOldPluginAddsNothing(t *testing.T) {
	t.Parallel()
	svc, _ := newService()
	got, err := svc.ChatSubagents(context.Background(), alice, backendMain, "s1")
	if err != nil {
		t.Fatal(err)
	}
	b := mustJSON(t, got)
	for _, k := range []string{"choice_profile", "profile", "profile_locked", "profile_settings", "routes", "overrides", "sep"} {
		if strings.Contains(string(b), `"`+k+`"`) {
			t.Errorf("answer has %s: %s", k, b)
		}
	}
}

// Each kind of change goes to the plugin as the one key it names, null for
// "use the profile's setting"; a refusal comes back as a bad value with
// the plugin's words.
func TestChangeChatSubagents(t *testing.T) {
	t.Parallel()
	svc, p := newService()
	ctx := context.Background()
	on, text := true, "Bulk reading only."
	changes := []hub.SubagentsChange{
		{Profile: "p_1"},
		{RouteAuto: map[string]*bool{haiku: &on, kimi: nil}},
		{RouteDescriptions: map[string]*string{haiku: &text, kimi: nil}},
		{Auxiliary: map[string]*hub.ModelRef{"compression": {Provider: "custom", Model: "qwen"}, "approval": nil}},
		{Choice: kimi},
	}
	want := []string{`{"profile":"p_1"}`, `{"route_auto":{"haiku":true,"kimi":null}}`,
		`{"route_descriptions":{"haiku":"Bulk reading only.","kimi":null}}`,
		`{"auxiliary":{"approval":null,"compression":{"provider":"custom","model":"qwen"}}}`, `{"choice":"kimi"}`}
	for i, c := range changes {
		got, err := svc.ChangeChatSubagents(ctx, alice, backendMain, "prof", c)
		if err != nil || got.Profile == nil || got.Profile.Name != "Security work" {
			t.Fatalf("change %d = %+v, %v", i, got, err)
		}
		if p.bodies[len(p.bodies)-1] != want[i] {
			t.Errorf("body %d = %s, want %s", i, p.bodies[len(p.bodies)-1], want[i])
		}
	}
	_, err := svc.ChangeChatSubagents(ctx, alice, backendMain, "prof", hub.SubagentsChange{Profile: "fenced"})
	if !errors.Is(err, hub.ErrBadValue) || !strings.Contains(err.Error(), "This chat must stay on Open models.") {
		t.Fatalf("fenced = %v", err)
	}
	if _, err := svc.ChangeChatSubagents(ctx, alice, backendMain, "prof", hub.SubagentsChange{}); !errors.Is(err, hub.ErrBadValue) {
		t.Fatalf("empty change = %v", err)
	}
	if _, err := svc.ChangeChatSubagents(ctx, alice, backendMain, "prof", hub.SubagentsChange{Choice: "auto", Profile: "p_1"}); !errors.Is(err, hub.ErrBadValue) {
		t.Fatalf("two changes = %v", err)
	}
}

func TestChatSubagentsRefusals(t *testing.T) {
	t.Parallel()
	svc, _ := newService()
	ctx := context.Background()
	if _, err := svc.ChatSubagents(ctx, "mallory", backendMain, "s1"); !errors.Is(err, hub.ErrForbidden) {
		t.Fatalf("other user: %v", err)
	}
	if _, err := svc.ChatSubagents(ctx, alice, bare, "s1"); !errors.Is(err, hub.ErrNoSubagentRoutes) {
		t.Fatalf("no plugin: %v", err)
	}
	if _, err := svc.ChatSubagents(ctx, alice, "unknown", "s1"); !errors.Is(err, hub.ErrForbidden) {
		t.Fatalf("unknown backend: %v", err)
	}
}
