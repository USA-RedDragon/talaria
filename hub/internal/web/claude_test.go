package web_test

import (
	"context"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/claude"
	"github.com/USA-RedDragon/talaria/hub/internal/claude/claudetest"
	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

func do(t *testing.T, c *http.Client, method, u, csrf, origin string) (*http.Response, string) {
	t.Helper()
	if method == http.MethodPost {
		return post(t, c, u, csrf, origin, map[string]string{})
	}
	req, _ := http.NewRequestWithContext(context.Background(), method, u, nil)
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

const (
	signIn1     = "si1"
	fieldSignIn = "signin_id"
)

func TestClaudeAPI(t *testing.T) {
	t.Parallel()
	var e *hubEnv
	var lk sync.RWMutex
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		cfg.Backends[0].Users = []string{userAlice, userBob}
		cfg.Claude.Admins = []string{claudeAdminPC}
		admins, _ := cfg.Claude.AdminMap()
		d := gateway.NewDialer(gateway.Credentials{BaseURL: cfg.Backends[0].URL, Provider: providerBasic, Username: clientID, Password: "pw"})
		opts.Claude = claude.New(claude.Options{Access: lateAccess{&e, &lk}, Admins: admins, Requesters: map[string]device.Requester{"pc": d}})
	})
	plugin := claudetest.New(e.gw)
	base := e.url + "/api/claude/pc/accounts"

	alice := client(t)
	m := login(t, e, alice)
	if _, body := get(t, alice, e.url+"/api/me"); !strings.Contains(body, `"claude":true`) || !strings.Contains(body, `"claude_admin":true`) {
		t.Fatalf("me = %s", body)
	}
	if resp, body := get(t, alice, base+"?usage=1"); resp.StatusCode != http.StatusOK || !strings.Contains(body, `"admin":true`) ||
		!strings.Contains(body, `"provider":"claude-account1"`) {
		t.Fatalf("accounts = %d %s", resp.StatusCode, body)
	}
	if resp, _ := do(t, alice, http.MethodPost, base+"/account1/signin", "", ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("start without CSRF = %d", resp.StatusCode)
	}
	if resp, _ := do(t, alice, http.MethodPost, base+"/account1/signin", m.CSRF, "https://evil.example"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("start cross origin = %d", resp.StatusCode)
	}
	if resp, _ := do(t, alice, http.MethodDelete, base+"/account1/signin", "", ""); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cancel without CSRF = %d", resp.StatusCode)
	}
	if plugin.CallCount("POST") != 0 || plugin.CallCount("DELETE") != 0 {
		t.Fatal("a refused request reached the plugin")
	}
	resp, body := do(t, alice, http.MethodPost, base+"/account1/signin", m.CSRF, e.url)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"url":"https://claude.com/cai/oauth/authorize`) {
		t.Fatalf("start = %d %s", resp.StatusCode, body)
	}
	code := base + "/account1/signin/code"
	if resp, _ := post(t, alice, code, "", "", map[string]string{fieldSignIn: signIn1, fieldCode: claudetest.GoodCode}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("code without CSRF = %d", resp.StatusCode)
	}
	resp, body = post(t, alice, code, m.CSRF, e.url, map[string]string{fieldSignIn: signIn1, fieldCode: "bad"})
	if resp.StatusCode != http.StatusBadRequest || strings.Contains(body, "bad\"") {
		t.Fatalf("bad code = %d %s", resp.StatusCode, body)
	}
	resp, body = post(t, alice, code, m.CSRF, e.url, map[string]string{fieldSignIn: "old", fieldCode: claudetest.GoodCode})
	if resp.StatusCode != http.StatusConflict || strings.Contains(body, claudetest.GoodCode) {
		t.Fatalf("stale sign-in = %d %s", resp.StatusCode, body)
	}
	resp, body = post(t, alice, code, m.CSRF, e.url, map[string]string{fieldSignIn: signIn1, fieldCode: claudetest.GoodCode})
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"state":"succeeded"`) || !strings.Contains(body, "alice@example.com") ||
		strings.Contains(body, claudetest.GoodCode) || resp.Header.Get("Cache-Control") != noStore {
		t.Fatalf("code = %d %s", resp.StatusCode, body)
	}

	bob := client(t)
	e.is.as("sub-bob", userBob, "family")
	mb := login(t, e, bob)
	if _, body := get(t, bob, base); !strings.Contains(body, `"admin":false`) {
		t.Fatalf("bob's accounts = %s", body)
	}
	for _, method := range []string{http.MethodPost, http.MethodGet, http.MethodDelete} {
		if resp, _ := do(t, bob, method, base+"/account1/signin", mb.CSRF, e.url); resp.StatusCode != http.StatusForbidden {
			t.Fatalf("bob %s sign-in = %d", method, resp.StatusCode)
		}
	}
	if resp, _ := post(t, bob, code, mb.CSRF, e.url, map[string]string{fieldSignIn: signIn1, fieldCode: claudetest.GoodCode}); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("bob code = %d", resp.StatusCode)
	}
	if resp, _ := get(t, bob, e.url+"/api/claude/home/accounts"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("backend without the plugin = %d", resp.StatusCode)
	}
}

func TestClaudePoolAPI(t *testing.T) {
	t.Parallel()
	var e *hubEnv
	var lk sync.RWMutex
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		cfg.Backends[0].Users = []string{userAlice}
		d := gateway.NewDialer(gateway.Credentials{BaseURL: cfg.Backends[0].URL, Provider: providerBasic, Username: clientID, Password: "pw"})
		opts.Claude = claude.New(claude.Options{Access: lateAccess{&e, &lk}, Requesters: map[string]device.Requester{"pc": d}})
	})
	plugin := claudetest.New(e.gw)
	plugin.Lock()
	plugin.Pools["s1"] = claude.Pool{Account: "account2", Pinned: true}
	plugin.Unlock()
	alice := client(t)
	login(t, e, alice)
	if resp, body := get(t, alice, e.url+"/api/claude/pc/pool?session=s1&model=m"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(body, `"account":"account2"`) || !strings.Contains(body, `"pinned":true`) {
		t.Fatalf("pool = %d %s", resp.StatusCode, body)
	}
	if n := plugin.CallCount("GET /pool?model=m&session=s1"); n != 1 {
		t.Fatalf("plugin calls = %v", plugin.Calls)
	}
}

// TestClaudePooledCreditsAPI: the Usage JSON carries the pooled credits and
// the pool answer its fallback, and an old plugin's pool answer neither.
func TestClaudePooledCreditsAPI(t *testing.T) {
	t.Parallel()
	var e *hubEnv
	var lk sync.RWMutex
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		cfg.Backends[0].Users = []string{userAlice}
		d := gateway.NewDialer(gateway.Credentials{BaseURL: cfg.Backends[0].URL, Provider: providerBasic, Username: clientID, Password: "pw"})
		opts.Claude = claude.New(claude.Options{Access: lateAccess{&e, &lk}, Requesters: map[string]device.Requester{"pc": d}})
	})
	plugin := claudetest.New(e.gw)
	alice := client(t)
	login(t, e, alice)
	usage, pool := e.url+"/api/claude/pc/accounts?usage=1", e.url+"/api/claude/pc/pool?session=s1&model=m"
	if _, body := get(t, alice, pool); strings.Contains(body, `"fallback"`) || strings.Contains(body, `"ran_on_credits"`) {
		t.Fatalf("old plugin pool = %s", body)
	}
	left := 62.5
	plugin.Lock()
	plugin.Pooled = &claude.PooledCredits{Provider: "claude-credits", Keys: 2, TotalLeftUSD: &left, Next: "account1"}
	plugin.Pools["s2"] = claude.Pool{Fallback: &claude.Fallback{Provider: "claude-credits", Account: "caam", APIProvider: "claude-api-caam", LeftUSD: &left, Message: "All limits."}}
	plugin.Unlock()
	if _, body := get(t, alice, usage); !strings.Contains(body, `"credits":{"provider":"claude-credits","keys":2,"total_left_usd":62.5`) ||
		!strings.Contains(body, `"next":"account1"`) {
		t.Fatalf("usage = %s", body)
	}
	pool = strings.Replace(pool, "session=s1", "session=s2", 1)
	if _, body := get(t, alice, pool); !strings.Contains(body, `"fallback":{"provider":"claude-credits","account":"caam"`) ||
		!strings.Contains(body, `"left_usd":62.5`) {
		t.Fatalf("pool = %s", body)
	}
}

func TestNewChatModelsAPI(t *testing.T) {
	t.Parallel()
	var e *hubEnv
	var lk sync.RWMutex
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		cfg.Backends[0].Users = []string{userAlice}
		d := gateway.NewDialer(gateway.Credentials{BaseURL: cfg.Backends[0].URL, Provider: providerBasic, Username: clientID, Password: "pw"})
		opts.Claude = claude.New(claude.Options{Access: lateAccess{&e, &lk}, Requesters: map[string]device.Requester{"pc": d}})
	})
	opts := claudetest.NewChatGPT(e.gw)
	yes := true
	opts.Lock()
	opts.Model, opts.Provider, opts.ContextLength = "claude-sonnet-5-5[1m]", pinnedProv, 1000000
	opts.Rows = []claude.ProviderRow{{Slug: pinnedProv, Authenticated: &yes, Models: []string{"claude-sonnet-5-5[1m]"}}}
	opts.Unlock()
	alice := client(t)
	login(t, e, alice)
	resp, body := get(t, alice, e.url+"/api/backends/pc/models")
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"model":"claude-sonnet-5-5[1m]"`) ||
		!strings.Contains(body, `"provider":"claude-pool"`) || !strings.Contains(body, `"context_length":1000000`) ||
		!strings.Contains(body, `"efforts":[`) {
		t.Fatalf("models = %d %s", resp.StatusCode, body)
	}
	if resp, _ := get(t, alice, e.url+"/api/backends/home/models"); resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusNotFound {
		t.Fatalf("models of a backend alice cannot use = %d", resp.StatusCode)
	}
	if resp, _ := get(t, client(t), e.url+"/api/backends/pc/models"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous models = %d", resp.StatusCode)
	}
}

// TestMeClaudeNeedsPlugin: /api/me says claude only when some backend's
// Hermes has the Claude accounts plugin.
func TestMeClaudeNeedsPlugin(t *testing.T) {
	t.Parallel()
	for _, plugin := range []bool{false, true} {
		var e *hubEnv
		var lk sync.RWMutex
		setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
			cfg.Backends[0].Users = []string{userAlice}
			d := gateway.NewDialer(gateway.Credentials{BaseURL: cfg.Backends[0].URL, Provider: providerBasic, Username: clientID, Password: "pw"})
			opts.Claude = claude.New(claude.Options{Access: lateAccess{&e, &lk}, Requesters: map[string]device.Requester{"pc": d}})
		})
		if plugin {
			claudetest.New(e.gw)
		}
		alice := client(t)
		login(t, e, alice)
		_, body := get(t, alice, e.url+"/api/me")
		if got := strings.Contains(body, `"claude":true`); got != plugin {
			t.Errorf("plugin=%v: me = %s", plugin, body)
		}
	}
}

// bob is a Claude admin of pc without access to it: he sees its accounts
// and signs them in, and the hub refuses him everything else of it.
func TestClaudeAdminWithoutAccess(t *testing.T) {
	t.Parallel()
	var e *hubEnv
	var lk sync.RWMutex
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		cfg.Backends[0].Users = []string{userAlice}
		cfg.Users = append(cfg.Users, config.User{Sub: "sub-carol", Name: "carol"})
		cfg.Claude.Admins = []string{"alice=pc", "bob=pc"}
		admins, _ := cfg.Claude.AdminMap()
		d := gateway.NewDialer(gateway.Credentials{BaseURL: cfg.Backends[0].URL, Provider: providerBasic, Username: clientID, Password: "pw"})
		opts.Claude = claude.New(claude.Options{Access: lateAccess{&e, &lk}, Admins: admins, Requesters: map[string]device.Requester{"pc": d},
			Names: map[string]string{"pc": "Home PC"}})
	})
	plugin := claudetest.New(e.gw)
	base := e.url + "/api/claude/pc/accounts"
	bob := client(t)
	e.is.as("sub-bob", userBob, "family")
	m := login(t, e, bob)
	if _, body := get(t, bob, e.url+"/api/me"); !strings.Contains(body, `"claude":true`) || !strings.Contains(body, `"claude_admin":true`) {
		t.Fatalf("me = %s", body)
	}
	if _, body := get(t, bob, e.url+"/api/backends"); strings.Contains(body, `"pc"`) {
		t.Fatalf("backends list a backend bob cannot use: %s", body)
	}
	if resp, body := get(t, bob, e.url+"/api/claude/admin-backends"); resp.StatusCode != http.StatusOK ||
		!strings.Contains(body, `"id":"pc"`) || !strings.Contains(body, `"name":"Home PC"`) {
		t.Fatalf("admin backends = %d %s", resp.StatusCode, body)
	}
	if resp, body := get(t, bob, base+"?usage=1"); resp.StatusCode != http.StatusOK || !strings.Contains(body, `"admin":true`) ||
		!strings.Contains(body, `"provider":"claude-account1"`) || strings.Contains(body, "openai-codex") {
		t.Fatalf("accounts = %d %s", resp.StatusCode, body)
	}
	if resp, _ := get(t, bob, base+"/account1/usage"); resp.StatusCode != http.StatusOK {
		t.Fatalf("usage = %d", resp.StatusCode)
	}
	if resp, _ := get(t, bob, base+"/"+claude.ChatGPTAccount+"/usage"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("ChatGPT usage = %d", resp.StatusCode)
	}
	resp, body := do(t, bob, http.MethodPost, base+"/account1/signin", m.CSRF, e.url)
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"url":"https://claude.com/cai/oauth/authorize`) {
		t.Fatalf("start = %d %s", resp.StatusCode, body)
	}
	resp, body = post(t, bob, base+"/account1/signin/code", m.CSRF, e.url, map[string]string{fieldSignIn: signIn1, fieldCode: claudetest.GoodCode})
	if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"state":"succeeded"`) {
		t.Fatalf("code = %d %s", resp.StatusCode, body)
	}
	// Chat access stays closed.
	if resp, _ := get(t, bob, e.url+"/api/claude/pc/pool?session=s1&model=m"); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("pool = %d", resp.StatusCode)
	}
	if resp, _ := get(t, bob, e.url+"/api/usage/pc?days=30"); resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusNotFound {
		t.Fatalf("chat usage = %d", resp.StatusCode)
	}
	_ = plugin

	// carol is no admin: refused everything, and the list is empty.
	carol := client(t)
	e.is.as("sub-carol", "carol", "family")
	mc := login(t, e, carol)
	if resp, _ := get(t, carol, base); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("carol accounts = %d", resp.StatusCode)
	}
	if resp, _ := do(t, carol, http.MethodPost, base+"/account1/signin", mc.CSRF, e.url); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("carol start = %d", resp.StatusCode)
	}
	if _, body := get(t, carol, e.url+"/api/claude/admin-backends"); strings.TrimSpace(body) != "[]" {
		t.Fatalf("carol's admin backends = %s", body)
	}
}

func TestChatGPTSignInBar(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bin := chromePath(t)
	for _, state := range []string{"", "signin_required"} {
		var e *hubEnv
		var lk sync.RWMutex
		setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
			cfg.Backends[0].Users = []string{userAlice}
			d := gateway.NewDialer(gateway.Credentials{BaseURL: cfg.Backends[0].URL, Provider: providerBasic, Username: clientID, Password: "pw"})
			opts.Claude = claude.New(claude.Options{Access: lateAccess{&e, &lk}, Requesters: map[string]device.Requester{"pc": d}})
		})
		plugin := claudetest.New(e.gw)
		plugin.SetLoggedIn("account1", true, "owner@example.org")
		e.gw.AddSession(&gatewaytest.Session{ID: "parent", Title: "Parent", Live: true, StartedAt: 899, Provider: "claude-account1", Model: "claude-sonnet-5-5"})
		e.gw.Handle("GET "+claude.ModelOptionsPath, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			row := `{"slug":"openai-codex","authenticated":true,"usage":{"windows":[{"label":"Session","used_percent":100}]}}`
			if state != "" {
				row = `{"slug":"openai-codex","authenticated":false,"auth_state":"signin_required","models":[]}`
			}
			_, _ = io.WriteString(w, `{"providers":[`+row+`]}`)
		}), true)
		e.gw.AddSession(&gatewaytest.Session{ID: "s1", Title: "Demo", Live: true, StartedAt: 900, Provider: claude.ChatGPTProvider, Model: "gpt-6.3-astra"})
		cmd := browserCmd(t.Context(), t, node, "testdata/chatgptsignin/run.js", bin, e.url, t.TempDir(), state)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("auth state %q: %v\n%s", state, err, out)
		}
	}
}
