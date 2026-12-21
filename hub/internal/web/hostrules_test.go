package web_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/models"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

const hostRulesAPI = "/api/model/host-rules"
const hostRulesPC = "/api/backends/pc/host-rules"
const hostRulesDoc = `{"version":1,"revision":0,"rules":{},"capabilities":[]}`
const hostRulesConflict = "revision_conflict"

type hostRulesRequester func(context.Context, string, string, []byte) (*http.Response, error)

func (f hostRulesRequester) Request(ctx context.Context, method, path string, body []byte) (*http.Response, error) {
	return f(ctx, method, path, body)
}

func hostRulesResponse(status int, doc string) (*http.Response, error) {
	rec := httptest.NewRecorder()
	rec.WriteHeader(status)
	_, _ = io.WriteString(rec, doc)
	return rec.Result(), nil
}

func hostRulesSetup(t *testing.T, req device.Requester, admin bool) *hubEnv {
	t.Helper()
	var e *hubEnv
	var mu sync.RWMutex
	setupInto(&e, &mu, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		cfg.Models.Admins = []string{bobHome}
		if admin {
			cfg.Models.Admins = append(cfg.Models.Admins, userAlice+"=pc")
		}
		opts.Models = models.New(models.Options{Access: lateAccess{&e, &mu}, Backends: cfg.Backends,
			Requesters: map[string]device.Requester{"pc": req, backendHome: req}})
	})
	return e
}

func TestHostRulesReadForBackendUsers(t *testing.T) {
	t.Parallel()
	seen := make(chan string, 1)
	e := hostRulesSetup(t, hostRulesRequester(func(_ context.Context, method, path string, _ []byte) (*http.Response, error) {
		select {
		case seen <- method + " " + path:
		default:
		}
		return hostRulesResponse(http.StatusOK, `{"version":1,"revision":2,"rules":{},"capabilities":[{"connection_id":"openrouter","model":"vendor/exact+variant","surface":"chat_completions","selector_scope":"provider_slug_scope","weight_formats":true,"ordered_group":true,"catalog_source":"openrouter_public","catalog_status":"fresh","observed_at":1.5,"hosts":[{"selector":"vendor/fp8","reported_format":"fp8","input_per_token":"0.000001","output_per_token":null,"url":"private"}],"credentials":"private"}]}`)
	}), false)
	c := client(t)
	e.is.as("sub-alice", userAlice)
	login(t, e, c)
	path := e.url + hostRulesPC + "?model=vendor%2Fexact%2Bvariant&connection_id=openrouter&refresh=true&forbidden=ignored"
	status, out, body := call(t, c, http.MethodGet, path, "", nil)
	if status != http.StatusOK || out["revision"] != float64(2) || !strings.Contains(body, `"selector":"vendor/fp8"`) || strings.Contains(body, "private") {
		t.Fatalf("read = %d %s", status, body)
	}
	select {
	case got := <-seen:
		if want := "GET " + hostRulesAPI + "?connection_id=openrouter&model=vendor%2Fexact%2Bvariant&refresh=true"; got != want {
			t.Fatalf("agent request = %q, want %q", got, want)
		}
	default:
		t.Fatal("no agent request")
	}
	if status, _, body := call(t, c, http.MethodGet, e.url+"/api/backends/home/host-rules", "", nil); status != http.StatusForbidden {
		t.Fatalf("another backend = %d %s", status, body)
	}
	if status, _, body := call(t, c, http.MethodGet, e.url+hostRulesPC+"?model=vendor%2Fexact", "", nil); status != http.StatusBadRequest {
		t.Fatalf("unpaired capability query = %d %s", status, body)
	}
	select {
	case got := <-seen:
		t.Fatalf("invalid request reached agent: %s", got)
	default:
	}
}

func TestHostRulesWriteRequiresModelAdmin(t *testing.T) {
	t.Parallel()
	e := hostRulesSetup(t, hostRulesRequester(func(_ context.Context, method, path string, _ []byte) (*http.Response, error) {
		if method == http.MethodPut {
			t.Errorf("unauthorized write reached %s", path)
		}
		return hostRulesResponse(http.StatusOK, hostRulesDoc)
	}), false)
	c := client(t)
	e.is.as("sub-alice", userAlice)
	m := login(t, e, c)
	if status, _, body := call(t, c, http.MethodPut, e.url+hostRulesPC, m.CSRF, json.RawMessage(`{"release_id":"release-1","expected_revision":0,"rule":null}`)); status != http.StatusForbidden {
		t.Fatalf("write = %d %s", status, body)
	}
}

func TestHostRulesWritePreservesAgentResponses(t *testing.T) {
	t.Parallel()
	const update = `{"release_id":"release-1","expected_revision":4,"rule":{"targets":[{"connection_id":"deepinfra","model":"vendor/exact","selector":null}],"try_next":false,"formats":[],"bindings":[{"connection_id":"openrouter","model":"vendor/previous"}]}}`
	const deletion = `{"release_id":"release-1","expected_revision":5,"rule":null}`
	for _, tc := range []struct {
		name      string
		payload   string
		status    int
		agent     string
		wantCode  string
		wantValue float64
	}{
		{"save", update, http.StatusOK, `{"version":1,"revision":5,"rules":{}}`, "", 5},
		{"delete", deletion, http.StatusOK, `{"version":1,"revision":6,"rules":{}}`, "", 6},
		{"conflict", update, http.StatusConflict, `{"error":"revision_conflict","message":"Expected revision 4; found 6","revision":6}`, hostRulesConflict, 6},
		{"refusal", update, http.StatusUnprocessableEntity, `{"error":"no_eligible_host","message":"No eligible host"}`, "no_eligible_host", 0},
		{"unavailable", update, http.StatusServiceUnavailable, `{"error":"host_rules_unavailable","message":"Model host rules are unavailable"}`, "host_rules_unavailable", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := hostRulesSetup(t, hostRulesRequester(func(_ context.Context, method, path string, b []byte) (*http.Response, error) {
				if method != http.MethodPut || path != hostRulesAPI || string(b) != tc.payload {
					t.Errorf("agent request = %s %s %s", method, path, b)
				}
				return hostRulesResponse(tc.status, tc.agent)
			}), true)
			c := client(t)
			e.is.as("sub-alice", userAlice)
			m := login(t, e, c)
			status, out, body := call(t, c, http.MethodPut, e.url+hostRulesPC, m.CSRF, json.RawMessage(tc.payload))
			if status != tc.status || (tc.wantCode != "" && out["error"] != tc.wantCode) || (tc.wantValue != 0 && out["revision"] != tc.wantValue) {
				t.Fatalf("write = %d %s", status, body)
			}
		})
	}
}

func TestHostRulesOldAgent(t *testing.T) {
	t.Parallel()
	for _, agentStatus := range []int{http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusOK} {
		e := hostRulesSetup(t, hostRulesRequester(func(context.Context, string, string, []byte) (*http.Response, error) {
			return hostRulesResponse(agentStatus, `{"detail":"Not Found"}`)
		}), true)
		c := client(t)
		e.is.as("sub-alice", userAlice)
		login(t, e, c)
		if status, out, body := call(t, c, http.MethodGet, e.url+hostRulesPC, "", nil); status != http.StatusNotFound || out["error"] != "host_rules_unsupported" {
			t.Fatalf("old agent HTTP %d mapped to %d %s", agentStatus, status, body)
		}
	}
}
