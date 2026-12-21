package web_test

import (
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/models/modelstest"
)

const (
	missingBalance         = "null"
	oldGatewayMode         = "old-gateway"
	openRouterBalanceHub   = "/api/models/pc/openrouter/balance"
	openRouterBalanceAgent = "GET /api/model/openrouter/balance"
	openRouterDemoModel    = "deepseek/deepseek-v4.1-flash-1214"
	openRouterDemoBalance  = `{"provider":"openrouter","balance_usd":12.4,"bought_usd":150,"spent_week_usd":3.1,"spent_day_usd":0.8,"key_limit_remaining_usd":12.4,"observed_at":"2026-12-20T12:00:00Z","key":"do-not-forward"}`
)

func openRouterHermes(balance string) *modelstest.Hermes {
	pc := modelstest.New()
	pc.Keys[varOpenRouter] = "fixture-openrouter-key"
	pc.Keys["DEEPSEEK_API_KEY"] = "fixture-deepseek-key"
	pc.Model, pc.Provider = openRouterDemoModel, provOpenRouter
	pc.OpenRouterBalance = balance
	return pc
}

func TestOpenRouterBalanceAPI(t *testing.T) {
	t.Parallel()
	e := setupModelsWith(t, openRouterHermes(openRouterDemoBalance))
	c := client(t)
	url := e.url + openRouterBalanceHub
	if response, _ := get(t, c, url); response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d", response.StatusCode)
	}
	login(t, e.hubEnv, c)
	for range 2 {
		resp, body := get(t, c, url)
		if resp.StatusCode != http.StatusOK || !strings.Contains(body, `"balance_usd":12.4`) || strings.Contains(body, "do-not-forward") {
			t.Fatalf("balance = %d %s", resp.StatusCode, body)
		}
		if got := resp.Header.Get("Cache-Control"); got != noStore {
			t.Errorf("Cache-Control = %q", got)
		}
	}
	if got := e.pc.Count(openRouterBalanceAgent); got != 1 {
		t.Errorf("gateway calls = %d, want 1", got)
	}
}

func TestOpenRouterBalanceAPINoModelsService(t *testing.T) {
	t.Parallel()
	e := setup(t)
	c := client(t)
	login(t, e, c)
	resp, _ := get(t, c, e.url+openRouterBalanceHub)
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", resp.StatusCode)
	}
}

func TestOpenRouterBalanceAPIUnreadable(t *testing.T) {
	t.Parallel()
	for name, data := range map[string]string{
		"older gateway": "",
		"no key":        missingBalance,
		"incomplete":    `{"provider":"openrouter","balance_usd":0}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := setupModelsWith(t, openRouterHermes(data))
			c := client(t)
			login(t, e.hubEnv, c)
			for range 2 {
				resp, body := get(t, c, e.url+openRouterBalanceHub)
				if resp.StatusCode != http.StatusOK || strings.TrimSpace(body) != missingBalance {
					t.Fatalf("balance = %d %s", resp.StatusCode, body)
				}
			}
			if got := e.pc.Count(openRouterBalanceAgent); got != 1 {
				t.Errorf("gateway calls = %d, want 1", got)
			}
		})
	}
}

func TestOpenRouterBalanceChrome(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for _, mode := range []string{"chat-balance", "settings", oldGatewayMode} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			balance := openRouterDemoBalance
			if mode == oldGatewayMode {
				balance = ""
			}
			e := setupModelsWith(t, openRouterHermes(balance), func(cfg *config.Config) {
				cfg.Models.Admins = []string{userAlice + "=pc"}
			})
			e.is.as("sub-alice", userAlice)
			msgs := []map[string]any{{kRole: roleUser, kText: "Pick up the save system port."}, {kRole: roleAssistant, kText: "The save format is documented. Next I’ll wire up loading and test a round trip."}}
			e.gw.AddSession(&gatewaytest.Session{ID: "or-demo", Title: "Port the save system", Live: true, StartedAt: 900, Messages: msgs, Model: openRouterDemoModel, Provider: provOpenRouter})
			e.gw.AddSession(&gatewaytest.Session{ID: "local-demo", Title: "Local chat", Live: true, StartedAt: 800, Model: "local-model", Provider: "local"})
			cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "openrouter", "run.js"), chromePath(t), e.url, t.TempDir(), mode)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if got := e.pc.Count(openRouterBalanceAgent); got != 1 {
				t.Errorf("gateway calls = %d, want 1", got)
			}
		})
	}
}

func TestOpenRouterBalanceScript(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	cmd := exec.CommandContext(t.Context(), node, filepath.Join("testdata", "openrouter", "balance.js"), filepath.Join("static", "openrouter.js"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
