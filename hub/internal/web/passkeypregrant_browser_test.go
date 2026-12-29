package web_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/device/devicetest"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/scheduled"
	"github.com/USA-RedDragon/talaria/hub/internal/scheduled/scheduledtest"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
	"github.com/USA-RedDragon/talaria/passkeygrant"
	"github.com/USA-RedDragon/talaria/protocol"
)

const (
	pregrantPC           = "upstairs-pc"
	pregrantWork         = "Example work account"
	pregrantSecond       = "Example second account"
	pregrantWorkRef      = "v1.AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	pregrantAltRef       = "v1.BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBA"
	pregrantRPName       = "Example Login"
	pregrantRPNameKey    = "rp_name"
	pregrantAuditKey     = "audit"
	pregrantCredsKey     = "creds"
	pregrantTargetsKey   = "targets"
	pregrantGrantKey     = "grant"
	pregrantVersionKey   = "version"
	pregrantSelectionKey = "selection"
	pregrantViaKey       = "via"
	pregrantExpired      = "expired-oidc"
	pregrantHelperSource = "subagent"
)

type pregrantDevice struct {
	mu      sync.Mutex
	pub     ed25519.PublicKey
	id      string
	calls   []string
	grant   map[string]any
	audit   []map[string]any
	grantID string
	wanted  [2]passkeygrant.Target
	failed  bool
}

func (p *pregrantDevice) serve(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, r.Method)
	w.Header().Set("Content-Type", ctJSON)
	reply := func(body any) {
		if err := json.NewEncoder(w).Encode(body); err != nil {
			p.failed = true
		}
	}
	fail := func() {
		w.WriteHeader(http.StatusBadRequest)
		reply(map[string]string{keyError: "unexpected_fixture_request"})
	}
	switch r.Method {
	case http.MethodGet:
		grants := []map[string]any{}
		if p.grant != nil {
			grants = append(grants, p.grant)
		}
		reply(map[string]any{
			"selectable": true, modeLocked: false, keyGrants: grants, pregrantAuditKey: p.audit,
			pregrantCredsKey: []map[string]any{
				{keyRpID: pkuiHost, keyOrigin: pkuiOrigin, pregrantRPNameKey: pregrantRPName, keyAccount: pregrantWork, pregrantSelectionKey: pregrantWorkRef},
				{keyRpID: pkuiHost, keyOrigin: pkuiOrigin, pregrantRPNameKey: pregrantRPName, keyAccount: pregrantSecond, pregrantSelectionKey: pregrantAltRef},
			},
		})
	case http.MethodPost:
		var body struct{ Token string }
		if json.NewDecoder(r.Body).Decode(&body) != nil || p.grant != nil {
			fail()
			return
		}
		c, err := passkeygrant.Verify([]ed25519.PublicKey{p.pub}, body.Token, time.Now())
		if err != nil || c.Sub != userAlice || c.DeviceID != p.id || c.RpID != pkuiHost || c.Origin != pkuiOrigin ||
			c.Scope != passkeygrant.ScopeSelected || c.Via != kSettings || c.AuthTime == 0 || c.Selection != pregrantAltRef ||
			c.Account != pregrantSecond || len(c.Targets) != len(p.wanted) || !slices.Contains(c.Targets, p.wanted[0]) || !slices.Contains(c.Targets, p.wanted[1]) {
			fail()
			return
		}
		p.grantID = c.Nonce
		p.grant = map[string]any{
			"grant_id": p.grantID, keyRpID: c.RpID, keyOrigin: c.Origin, keyScope: c.Scope, keyAccount: c.Account,
			pregrantSelectionKey: c.Selection, pregrantTargetsKey: c.Targets, pregrantViaKey: c.Via, roleUser: c.Sub,
			keyGrantedAt: c.IssuedAt, keyAuthTime: c.AuthTime, keyVerified: true,
		}
		p.addAudit(pregrantGrantKey, "Permission granted")
		reply(map[string]any{pregrantGrantKey: p.grant})
	case http.MethodDelete:
		q := r.URL.Query()
		if p.grant == nil || q.Get("grant_id") != p.grantID || q.Get("origin") != pkuiOrigin {
			fail()
			return
		}
		p.addAudit("revoke", "Permission revoked")
		p.grant = nil
		reply(map[string]any{"revoked": true})
	default:
		fail()
	}
}

func (p *pregrantDevice) addAudit(op, result string) {
	p.audit = append([]map[string]any{{
		keyTime: time.Now().UnixMilli(), "op": op, keySite: pkuiHost, keyOrigin: pkuiOrigin,
		pregrantGrantKey: p.grantID, keyScope: p.grant[keyScope], keyAccount: p.grant[keyAccount], pregrantTargetsKey: p.grant[pregrantTargetsKey],
		pregrantViaKey: kSettings, fieldAction: "From Settings", keyResult: result,
	}}, p.audit...)
}

func setupPregrantBrowser(t *testing.T, authMode string) (*hubEnv, *pregrantDevice) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal("generate fixture signing key")
	}
	jobs := []passkeygrant.Target{
		{Kind: passkeygrant.TargetJob, ID: "orders-job", Name: "Order updates", Schedule: "Daily at 8 AM"},
		{Kind: passkeygrant.TargetJob, ID: "report-job", Name: "Weekly report", Schedule: "Mondays at 9 AM"},
	}
	chats := []passkeygrant.Target{
		{Kind: passkeygrant.TargetChat, ID: "trip-chat", Name: "Trip planning"},
		{Kind: passkeygrant.TargetChat, ID: "receipts-chat", Name: "Travel receipts"},
	}
	p := &pregrantDevice{pub: pub, wanted: [2]passkeygrant.Target{jobs[0], chats[0]}}
	var e *hubEnv
	var lk sync.RWMutex
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, st *store.Store) {
		if authMode == config.AuthProxy {
			cfg.Auth = config.Auth{Mode: config.AuthProxy, TrustedProxies: []string{"127.0.0.0/8", "::1"}, Proxy: config.Proxy{UserHeader: headerUser}}
			cfg.OIDC = config.OIDC{}
			cfg.Users = []config.User{{Sub: aliceIdentity, Name: userAlice}}
			cfg.UI.DefaultBackends = nil
			opts.Accounts, opts.Hasher = st, testHasher()
		}
		b := &cfg.Backends[0]
		b.Devices = true
		dialer := gateway.NewDialer(gateway.Credentials{BaseURL: b.URL, Provider: providerBasic, Username: b.Username, Password: b.Password})
		d, err := device.New(device.Options{Store: st, Access: late{&e, &lk}, Sessions: late{&e, &lk}, Backends: cfg.Backends,
			Dialers: map[string]device.Dialer{"pc": dialer}, Key: key, PublicURL: cfg.HTTP.PublicURL, Config: config.Device{Enabled: true}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(d.Drain)
		opts.Devices, opts.DeviceAPI, opts.Computers, opts.LoginGrants, opts.PasskeyGrants = st, d.Handler(), d, d, d
		opts.Scheduled = scheduled.New(scheduled.Options{
			Access: lateAccess{&e, &lk}, Backends: cfg.Backends, Requesters: map[string]scheduled.Requester{"pc": dialer}, Devices: st,
		})
	})
	switch authMode {
	case config.AuthProxy:
		h := e.ui.Handler()
		e.front.to(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proxied := r.Clone(r.Context())
			proxied.Header.Set(headerUser, aliceIdentity)
			h.ServeHTTP(w, proxied)
		}))
	case pregrantExpired:
		at := time.Now().Add(-2 * passkeygrant.AuthFreshWindow).Unix()
		e.is.mu.Lock()
		e.is.authTime = &at
		e.is.mu.Unlock()
	}
	dash := scheduledtest.New(e.gw)
	ctx := t.Context()
	dc, code, err := e.store.StartPairing(ctx, hub.PairingRequest{Name: pregrantPC, Hostname: "upstairs-pc.example.com"}, time.Minute)
	if err != nil {
		t.Fatal("start fixture pairing")
	}
	paired, err := e.store.ApprovePairing(ctx, code, userAlice, "pc", pregrantPC)
	if err != nil {
		t.Fatal("approve fixture pairing")
	}
	if poll, err := e.store.PollPairing(ctx, dc, 0); err != nil || poll.Status != hub.PairApproved {
		t.Fatal("finish fixture pairing")
	}
	p.id = paired.ID
	plugin := devicetest.NewPlugin(e.gw, "pc", pub)
	plugin.Connect(p.id, pregrantPC, protocol.Hello{Home: homeAlice, Roots: []string{homeAlice}})
	for _, chat := range chats {
		e.gw.AddSession(&gatewaytest.Session{ID: chat.ID, Title: chat.Name, StartedAt: float64(time.Now().Unix()), Live: true})
		plugin.SetBinding(chat.ID, p.id, homeAlice)
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "trip-helper", Title: "Trip helper", Source: pregrantHelperSource, Live: true, StartedAt: 100})
	plugin.SetBinding("trip-helper", p.id, homeAlice)
	e.gw.AddSession(&gatewaytest.Session{ID: "orders-run", Title: "Order updates run", Source: jobCron, CronJobID: jobs[0].ID, Live: true, StartedAt: 100})
	plugin.SetBinding("orders-run", p.id, homeAlice)
	choices := map[string]map[string]string{}
	owners := map[string]map[string]string{}
	for _, job := range jobs {
		dash.Add(map[string]any{"id": job.ID, fieldName: job.Name, jobSchedule: job.Schedule})
		choices[job.ID] = map[string]string{keyDeviceID: p.id, roleUser: userAlice}
		owners[job.ID] = map[string]string{roleUser: userAlice}
	}
	dash.Add(map[string]any{"id": "unbound-job", fieldName: "Unbound job", jobSchedule: "Daily"})
	e.gw.AddSession(&gatewaytest.Session{ID: "unbound-chat", Title: "Unbound chat", Live: true, StartedAt: 100})
	prefs, err := json.Marshal(map[string]any{pregrantVersionKey: 1, "jobs": choices, "job_owners": owners})
	if err != nil {
		t.Fatal(err)
	}
	e.gw.SetFile(scheduledtest.Home+"/device/browser.json", prefs)
	base := device.PluginBase + "/devices/" + p.id
	e.gw.Handle("GET "+base+"/passkey-grants", http.HandlerFunc(p.serve), true)
	e.gw.Handle("POST "+base+"/passkey-grants", http.HandlerFunc(p.serve), true)
	e.gw.Handle("DELETE "+base+"/passkey-grants/"+pkuiHost+"/selected", http.HandlerFunc(p.serve), true)
	return e, p
}

func runPasskeyPregrantChrome(t *testing.T, authMode string) *pregrantDevice {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	chrome := chromePath(t)
	e, p := setupPregrantBrowser(t, authMode)
	c := browserCmd(t.Context(), t, node, filepath.Join("testdata", "passkeypregrant", "run.js"), chrome, e.url, t.TempDir(), p.id, authMode)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return p
}

func TestPasskeyPregrantChrome(t *testing.T) {
	t.Parallel()
	p := runPasskeyPregrantChrome(t, "")
	p.mu.Lock()
	defer p.mu.Unlock()
	calls := strings.Join(p.calls, " ")
	if p.failed {
		t.Fatal("could not encode or deliver device fixture response")
	}
	if strings.Count(calls, "POST") != 1 || strings.Count(calls, "DELETE") != 1 ||
		!strings.Contains(calls, "POST GET") || !strings.Contains(calls, "DELETE GET") || p.grant != nil || len(p.audit) != 2 {
		t.Fatalf("expected one save and one exact revoke with independent readbacks; device methods: %s", calls)
	}
}

func TestPasskeyPregrantVerificationChrome(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{config.AuthProxy, pregrantExpired} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			p := runPasskeyPregrantChrome(t, mode)
			p.mu.Lock()
			defer p.mu.Unlock()
			if slices.Contains(p.calls, http.MethodPost) || slices.Contains(p.calls, http.MethodDelete) {
				t.Fatal("a request without recent verification reached the computer as a write")
			}
		})
	}
}
