package web_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/models"
	"github.com/USA-RedDragon/talaria/hub/internal/models/modelstest"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

const (
	flashRelease = "release-flash-1214"
	kimiRelease  = "release-kimi-31"
	flashID      = "deepseek/deepseek-v4.1-flash-1214"
	flashDirect  = "deepseek-ai/DeepSeek-V4.1-Flash-1214"
	kimiID       = "moonshotai/kimi-k3.1-pro"
	flashName    = "DeepSeek V4.1 Flash 1214"
	routerID     = "openrouter"
	modeEdit     = "edited"
	modeConflict = "conflict"
	modeRefused  = "refused"
	modeEmpty    = "empty"
	modeReadOnly = "readonly"
	modeMapped   = "mapped"
	modeVariants = "variants"
	catalogFresh = "fresh"
)

type browserHostAgent struct {
	fallback device.Requester
	mode     string
	mu       sync.Mutex
	revision int
	rules    map[string]json.RawMessage
	calls    []string
	writes   []hostRuleWrite
}

type hostRuleWrite struct {
	ReleaseID string          `json:"release_id"`
	Revision  int             `json:"expected_revision"`
	Rule      json.RawMessage `json:"rule"`
}

func newBrowserHostAgent(mode string) *browserHostAgent {
	m := modelstest.New()
	m.Keys["OPENROUTER_API_KEY"] = "synthetic-test-key"
	m.Provider, m.Model = routerID, flashID
	a := &browserHostAgent{fallback: m, mode: mode, rules: map[string]json.RawMessage{}}
	if mode != modeEmpty && mode != modeMapped {
		a.revision = 4
		a.rules[flashRelease] = json.RawMessage(seedFlash)
		a.rules[kimiRelease] = json.RawMessage(seedKimi)
	}
	return a
}

const seedFlash = `{"targets":[{"connection_id":"openrouter","model":"` + flashID + `","selector":"deepinfra"},{"connection_id":"openrouter","model":"` + flashID + `","selector":"siliconflow"}],"try_next":true,"formats":["fp8","mxfp8","bf16","fp16","fp32"],"bindings":[{"connection_id":"deepinfra","model":"` + flashDirect + `"}]}`
const seedKimi = `{"targets":[{"connection_id":"openrouter","model":"` + kimiID + `","selector":"deepinfra"}],"try_next":false,"formats":["bf16"]}`

const modelChoices = `{"providers":[{"id":"openrouter","name":"OpenRouter","models":[{"id":"` + flashID + `"},{"id":"` + kimiID + `"}]},{"id":"deepinfra","name":"DeepInfra","models":[{"id":"` + flashDirect + `"}]},{"id":"nous","name":"Nous Portal","models":[{"id":"` + flashID + `"}]}]}`

func (a *browserHostAgent) Request(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	u, err := url.Parse(path)
	if err != nil {
		return nil, err
	}
	switch u.Path {
	case "/api/model/options":
		return hostRulesResponse(http.StatusOK, `{"provider":"openrouter","model":"`+flashID+`","providers":[{"slug":"openrouter","name":"OpenRouter","authenticated":true,"models":["`+flashID+`","`+kimiID+`"]},{"slug":"deepinfra","name":"DeepInfra","authenticated":true,"models":["`+flashDirect+`"]},{"slug":"nous","name":"Nous Portal","authenticated":true,"models":["`+flashID+`"]}]}`)
	case hostRulesAPI:
		return a.hostRules(method, u, body)
	default:
		return a.fallback.Request(ctx, method, path, body)
	}
}

func (a *browserHostAgent) hostRules(method string, u *url.URL, body []byte) (*http.Response, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls = append(a.calls, method+" "+u.RequestURI())
	if a.mode == modeOld {
		return hostRulesResponse(http.StatusNotFound, `{"detail":"Not Found"}`)
	}
	doc := map[string]any{"version": 1, "revision": a.revision, "rules": a.rules}
	if method == http.MethodPut {
		var update hostRuleWrite
		if err := json.Unmarshal(body, &update); err != nil {
			return nil, err
		}
		a.writes = append(a.writes, update)
		if a.mode == modeConflict && len(a.writes) == 1 {
			a.revision++
			a.rules[flashRelease] = json.RawMessage(strings.Replace(seedFlash, `"try_next":true`, `"try_next":false`, 1))
		}
		if update.Revision != a.revision {
			return hostRulesResponse(http.StatusConflict, `{"error":"revision_conflict","message":"Expected revision 4; found 5","revision":5}`)
		}
		if a.mode == modeRefused {
			return hostRulesResponse(http.StatusUnprocessableEntity, `{"error":"no_eligible_host","message":"No allowed host can run this model. No request was sent to an unapproved host."}`)
		}
		a.revision++
		doc["revision"] = a.revision
		if string(update.Rule) == "null" {
			delete(a.rules, update.ReleaseID)
		} else {
			a.rules[update.ReleaseID] = update.Rule
		}
	} else {
		caps := []map[string]any{}
		if c, m := u.Query().Get("connection_id"), u.Query().Get("model"); c != "" {
			caps = append(caps, browserCapability(c, m))
		}
		doc["capabilities"] = caps
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return hostRulesResponse(http.StatusOK, string(b))
}

func browserCapability(conn, model string) map[string]any {
	capability := map[string]any{"connection_id": conn, "model": model, "surface": "chat_completions", "selector_scope": "none", "weight_formats": false, "ordered_group": false, "catalog_source": nil, "catalog_status": "not_applicable", "observed_at": nil, "hosts": []map[string]any{}}
	switch conn {
	case routerID:
		capability["selector_scope"], capability["weight_formats"], capability["ordered_group"] = "provider_slug_scope", true, true
		capability["catalog_source"], capability["catalog_status"], capability["observed_at"] = "openrouter_public", catalogFresh, 1797804000.5
		switch model {
		case flashID:
			capability["hosts"] = []map[string]any{
				browserHost("deepinfra", "fp8", "0.000000098", "0.000000294"),
				browserHost("siliconflow", "fp8", "7.5e-8", "3.0e-7"),
				browserHost("doubleword", "fp8", "0.000000070", "0.00000032"),
				browserHost("modelrun", "fp4", "0.000000035", "0.00000022"),
				browserHost("fireworks", nil, "0.00000015", "0.00000060"),
			}
		case kimiID:
			capability["hosts"] = []map[string]any{
				browserHost("deepinfra", "bf16", "0.00000190", "0.00000950"),
				browserHost("deepinfra", "fp4", "0.00000075", "0.00000300"),
				browserHost("morph", "fp8", "0.00000189", "0.000010526"),
				browserHost("relace", "fp4", "0.00000070", "0.00000800"),
			}
		}
	case provDeep:
		capability["selector_scope"] = "connection"
		capability["hosts"] = []map[string]any{browserHost(nil, nil, nil, nil)}
	}
	return capability
}

func browserHost(selector, format, input, output any) map[string]any {
	return map[string]any{"selector": selector, "reported_format": format, "input_per_token": input, "output_per_token": output}
}

func hostRulesBrowserSetup(t *testing.T, a *browserHostAgent) *hubEnv {
	t.Helper()
	var e *hubEnv
	var mu sync.RWMutex
	plugin := newFakePlugin(fakeOpts{onlyDefault: true})
	plugin.routes = []map[string]any{{fieldName: "flash", fieldProv: routerID, keyModel: flashID, kTitle: flashName, keyDesc: "A synthetic route for the exact release.", kAuto: true}}
	setupInto(&e, &mu, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		cfg.Models.Admins = []string{bobHome}
		if a.mode != modeReadOnly {
			cfg.Models.Admins = append(cfg.Models.Admins, userAlice+"=pc")
		}
		access := lateAccess{&e, &mu}
		settings := fakePlugins(access, map[string]*fakePlugin{"pc": plugin})
		opts.ModelSettings = settings
		opts.Models = models.New(models.Options{Access: access, Backends: cfg.Backends, Requesters: map[string]device.Requester{"pc": a}})
	})
	h := e.ui.Handler()
	e.front.to(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/backends/pc/models" {
			h.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Content-Type", ctJSON)
		_, _ = w.Write([]byte(modelChoices))
	}))
	return e
}

func TestHostRulesChrome(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for _, mode := range []string{modeEmpty, modeEdit, modeRefused, modeConflict, modeOld, modeReadOnly, modeMapped, modeVariants} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			chrome := chromePath(t)
			a := newBrowserHostAgent(mode)
			e := hostRulesBrowserSetup(t, a)
			e.is.as("sub-alice", userAlice)
			out, err := browserCmd(t.Context(), t, node, filepath.Join("testdata", "hostrules", "run.js"), chrome, e.url, t.TempDir(), mode).CombinedOutput()
			if err != nil || !strings.Contains(string(out), "ok "+mode) {
				t.Fatalf("%v\n%s", err, out)
			}
			a.mu.Lock()
			defer a.mu.Unlock()
			assertBrowserHostWrite(t, mode, a)
		})
	}
}

func assertBrowserHostWrite(t *testing.T, mode string, a *browserHostAgent) {
	t.Helper()
	if mode == modeOld || mode == modeReadOnly || mode == modeVariants {
		if len(a.writes) != 0 {
			t.Fatalf("agent received writes: %v", a.writes)
		}
		return
	}
	if len(a.writes) == 0 {
		t.Fatal("agent received no writes")
	}
	assertBrowserHostReads(t, mode, a.calls)
	if mode == modeEdit {
		first, second := a.writes[0], a.writes[len(a.writes)-1]
		if first.ReleaseID != flashRelease || first.Revision != 4 || !strings.Contains(string(first.Rule), `"bindings":[{"connection_id":"deepinfra","model":"`+flashDirect+`"}]`) || !strings.Contains(string(first.Rule), `"selector":"siliconflow"},{"connection_id"`) {
			t.Fatalf("wrong edited rule: %s", first.Rule)
		}
		if second.ReleaseID != kimiRelease || second.Revision != 5 || string(second.Rule) != "null" {
			t.Fatalf("wrong delete: %+v", second)
		}
	}
	if mode == modeEmpty && (a.writes[0].Revision != 0 || !strings.Contains(string(a.writes[0].Rule), `"selector":null`)) {
		t.Fatalf("new direct rule = %+v", a.writes[0])
	}
	if mode == modeMapped {
		const target = `"targets":[{"connection_id":"deepinfra","model":"` + flashDirect + `","selector":null}]`
		const original = `"bindings":[{"connection_id":"nous","model":"` + flashID + `"}]`
		if got := string(a.writes[0].Rule); a.writes[0].Revision != 0 || !strings.Contains(got, target) || !strings.Contains(got, original) {
			t.Fatalf("mapped rule must pin the new target and bind the original pair: %s", got)
		}
	}
}

func assertBrowserHostReads(t *testing.T, mode string, calls []string) {
	t.Helper()
	i := slices.Index(calls, "PUT "+hostRulesAPI)
	if i < 0 {
		t.Fatalf("agent call log is missing the host-rule PUT: %v", calls)
	}
	if mode != modeRefused && !slices.Contains(calls[i+1:], "GET "+hostRulesAPI) {
		t.Fatalf("no fresh read of the rule after the first write: %v", calls)
	}
	if mode == modeEdit {
		assertSingleInitialHostRulesRead(t, calls[:i])
	}
}

func assertSingleInitialHostRulesRead(t *testing.T, beforeSave []string) {
	t.Helper()
	reads := 0
	for _, call := range beforeSave {
		if call == "GET "+hostRulesAPI {
			reads++
		}
	}
	if reads != 1 {
		t.Fatalf("want one host-rule document read before the first save, got %d: %v", reads, beforeSave)
	}
}
