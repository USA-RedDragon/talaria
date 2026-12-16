//go:build linux

package firefoxtest_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/host"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const (
	managedEngine = "chromium"
	managedID     = "TALARIA_MANAGED_ID"
	managedRoot   = "TALARIA_MANAGED_ROOT"
	hostType      = "type"
	firstVersion  = "1.0.0"
	nextVersion   = "1.0.1"
)

func TestStageTwo(t *testing.T) {
	t.Parallel()
	engine := os.Getenv("TALARIA_STAGE_TWO")
	if engine == "" {
		t.Skip("only run the managed fixture on disposable runners")
	}
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Getenv("RUNNER_ENVIRONMENT") != "github-hosted" || os.Geteuid() == 0 {
		t.Fatal("need a non-root user on a disposable hosted runner")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 9*time.Minute)
	defer cancel()
	switch engine {
	case "firefox":
		b, bc, _ := startFirefoxWithFixture(ctx, t, func(profile, ext string, opts *broker.Options) {
			opts.AllowHosts = nil // no global loopback exception in the negative cases
			prefs := userJS + `user_pref("network.dns.localDomains", "` + strings.Join(blockerHostNames(), ",") + `");` + "\n"
			writeFile(t, filepath.Join(profile, "user.js"), []byte(prefs))
			// Same probe as the managed CRX. Append to the final background script
			// of this disposable add-on without touching the current/floor packages.
			path := filepath.Join(ext, "background.js")
			data := mustRead(t, path)
			writeFile(t, path, append(append(data, '\n'), mustRead(t, "testdata/blocker.js")...))
		})
		b.SetPluginVersion("0.32.63")
		if got := chromeEval(ctx, t, bc, probeJS); !strings.HasPrefix(got, "installed true") {
			t.Fatal(got)
		}
		checkBlocker(ctx, t, b, nil, func() []string {
			s := dlProbe(ctx, t, bc, false)
			if pickerShown(s) {
				t.Fatalf("LEAK: native picker: %v", s.Windows)
			}
			return s.Downloads
		})
	case managedEngine:
		dns := newBlockerDNS()
		b, data := startManaged(ctx, t, dns)
		initial := managedHello(ctx, t, b, firstVersion, broker.Hello{})
		cdp := browserObserver(ctx, t, data)
		// Exercise worker death without attaching a debugger to it. A new host
		// process, same installation and retained tab are all required.
		serveStageOne(ctx, t)
		var tab tabResult
		call(ctx, t, b, "tab_open", stageVisit(stageURL), &tab)
		stageTabs(ctx, t, b, tab)
		cdp.stopWorker(ctx, t, initial.ExtensionID)
		recovered := managedHello(ctx, t, b, firstVersion, initial)
		stageTabs(ctx, t, b, tab)
		call(ctx, t, b, "tab_close", map[string]any{keyTab: tab.TabID}, nil)
		advanceVersion(ctx, t, b)
		managedHello(ctx, t, b, nextVersion, recovered)
		cdp.send(ctx, t, "Browser.setDownloadBehavior", map[string]any{"behavior": "default", "eventsEnabled": true}, nil)
		checkBlocker(ctx, t, b, dns, func() []string { cdp.send(ctx, t, "Browser.getVersion", nil, nil); return cdp.downloads })
		cdp.checkObserver(ctx, t)
	default:
		t.Fatalf("invalid TALARIA_STAGE_TWO %q", engine)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	dir, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	data, err := dir.ReadFile(filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func startManaged(ctx context.Context, t *testing.T, dns *blockerDNS) (*broker.Broker, string) {
	t.Helper()
	root := t.TempDir()
	data := filepath.Join(root, "data")
	hosts := filepath.Join(data, "NativeMessagingHosts")
	for _, path := range []string{hosts, filepath.Join(data, "Default"), filepath.Join(root, "run")} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(data, "Default", "Preferences"), []byte(`{"download":{"prompt_for_download":true}}`))
	id := os.Getenv(managedID)
	bin := filepath.Join(root, "talaria")
	socket := filepath.Join(root, "state", broker.SocketName)
	b, err := broker.Listen(broker.Options{Path: socket, ExtensionID: id, Lookup: dns.Lookup})
	if err != nil {
		t.Fatal(err)
	}
	b.SetPluginVersion("0.32.63")
	go func() { _ = b.Serve(ctx) }()
	var key [32]byte
	if len(id) != len(key) {
		t.Fatal("bad extension ID length")
	}
	for i := range key {
		if id[i] < 'a' || id[i] > 'p' {
			t.Fatal("invalid extension ID")
		}
		key[i] = id[i]
	}
	flags := "-X main.ciManagedChromiumID=" + string(key[:])
	if out, err := exec.CommandContext(ctx, "go", "build", "-ldflags", flags, "-o", bin, "../../..").CombinedOutput(); err != nil {
		t.Fatalf("managed host: %v: %s", err, out)
	}
	m, err := json.Marshal(map[string]any{"name": host.Name, "description": "Talaria managed fixture", hostType: "stdio", "path": bin, "allowed_origins": []string{"chrome-extension://" + id + "/"}})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(hosts, host.Name+".json"), m)
	chrome, home := os.Getenv("TALARIA_MANAGED_BIN"), os.Getenv("TALARIA_MANAGED_HOME")
	if !filepath.IsAbs(chrome) || !filepath.IsAbs(home) || home != filepath.Join(os.Getenv(managedRoot), "home") {
		t.Fatal("missing private managed Chrome fixture")
	}
	args := []string{"--headless=new", "--user-data-dir=" + data, "--no-first-run", "--no-default-browser-check",
		"--disable-default-apps", "--remote-debugging-port=0", "--host-resolver-rules=MAP *.talaria.test 127.0.0.1", stageBlank}
	cmd := exec.CommandContext(ctx, "google-chrome-stable", args...)
	if cmd.Path != chrome {
		t.Fatalf("unexpected Chrome binary %s", cmd.Path)
	}
	cmd.Env = []string{"HOME=" + home, "TMPDIR=" + root, "PATH=" + os.Getenv("PATH"), broker.SocketEnv + "=" + socket,
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_DATA_HOME=" + filepath.Join(home, ".local", "share"), "XDG_CACHE_HOME=" + filepath.Join(home, ".cache"), "XDG_STATE_HOME=" + filepath.Join(home, ".local", "state"), "XDG_RUNTIME_DIR=" + filepath.Join(root, "run")}
	runChromium(t, cmd)
	return b, data
}

func managedHello(ctx context.Context, t *testing.T, b *broker.Broker, version string, prior broker.Hello) broker.Hello {
	t.Helper()
	expected := strings.TrimSpace(string(mustRead(t, filepath.Join(os.Getenv(managedRoot), "ext", version, "build.txt"))))
	wait, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		h, ok := b.Connected()
		if ok && h.HostPID != prior.HostPID && h.Version == version {
			if h.HostPID <= 0 || h.ExtensionID != os.Getenv(managedID) || h.Engine != managedEngine || h.InstallationID == "" || (prior.InstallationID != "" && prior.InstallationID != h.InstallationID) || h.Build == "" || h.Build != expected || !slices.Contains(h.Features, "admin") || !slices.Contains(h.Features, "webRequestBlocking") || !slices.Contains(h.Features, "daemon_dns") {
				t.Fatalf("bad policy identity: %+v", h)
			}
			t.Logf("managed hello: %+v", h)
			return h
		}
		select {
		case <-tick.C:
		case <-wait.Done():
			t.Fatalf("no new managed hello for %s: connected=%t latest=%+v", version, ok, h)
		}
	}
}

func advanceVersion(ctx context.Context, t *testing.T, b *broker.Broker) {
	t.Helper()
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(mustRead(t, os.Getenv("TALARIA_MANAGED_CA"))) {
		t.Fatal("invalid test CA")
	}

	port, err := strconv.ParseUint(strings.TrimSpace(string(mustRead(t, filepath.Join(os.Getenv(managedRoot), "port")))), 10, 16)
	if err != nil || port == 0 {
		t.Fatal("invalid fixture listener")
	}
	// The fixture is IPv4-only. Pin both its address and its ephemeral CA.
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dial net.Dialer
			return dial.DialContext(ctx, "tcp4", net.JoinHostPort(loopback, strconv.FormatUint(port, 10)))
		}}
	client := http.Client{Timeout: 10 * time.Second, Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://localhost/upgrade", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatal(resp.Status)
	}
	// The update listener can reload before the response reaches the broker.
	// Only a new, authenticated hello from the upgraded package is success.
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	raw, err := b.Call(wait, "check_update", map[string]any{})
	t.Logf("runtime.requestUpdateCheck: %s err=%v", raw, err)
}

// Browser-level CDP only: observe downloads and terminate the worker. Never
// attach to the worker or perform an agent operation over a debugger.
type observer struct {
	conn      *websocket.Conn
	seq       int
	downloads []string
}

func browserObserver(ctx context.Context, t *testing.T, data string) *observer {
	t.Helper()
	info := strings.Fields(string(mustRead(t, filepath.Join(data, "DevToolsActivePort"))))
	if len(info) != 2 {
		t.Fatal(info)
	}
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(wait, "ws://127.0.0.1:"+info[0]+info[1], nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return &observer{conn: conn}
}
func (c *observer) send(ctx context.Context, t *testing.T, method string, params any, out any) {
	t.Helper()
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c.seq++
	if params == nil {
		params = map[string]any{}
	}
	if err := wsjson.Write(wait, c.conn, map[string]any{"method": method, "id": c.seq, "params": params}); err != nil {
		t.Fatal(method, err)
	}
	for {
		var m struct {
			ID            int
			Method        string
			Params        struct{ URL string }
			Error, Result json.RawMessage
		}
		if err := wsjson.Read(wait, c.conn, &m); err != nil {
			t.Fatal(method, err)
		}
		if m.Method == "Browser.downloadWillBegin" {
			c.downloads = append(c.downloads, m.Params.URL)
		}
		if m.ID != c.seq {
			continue
		}
		if len(m.Error) != 0 {
			t.Fatalf("%s: %s", method, m.Error)
		}
		if out != nil {
			if err := json.Unmarshal(m.Result, out); err != nil {
				t.Fatal(method, err)
			}
		}
		return
	}
}
func (c *observer) stopWorker(ctx context.Context, t *testing.T, id string) {
	t.Helper()
	var targets struct {
		TargetInfos []struct {
			TargetID, Type, URL string
			Attached            bool
		}
	}
	c.send(ctx, t, "Target.getTargets", nil, &targets)
	for _, target := range targets.TargetInfos {
		if target.Type == "service_worker" && target.URL == "chrome-extension://"+id+"/worker.js" && !target.Attached {
			var r struct{ Success bool }
			c.send(ctx, t, "Target.closeTarget", map[string]any{"targetId": target.TargetID}, &r)
			if !r.Success {
				t.Fatal("worker not stopped")
			}
			return
		}
	}
	t.Fatalf("no unattached managed worker: %+v", targets)
}
func (c *observer) checkObserver(ctx context.Context, t *testing.T) {
	t.Helper()
	// Prove native download creation would actually be visible in headless
	// mode. This disposable control tab is deliberately not an agent tab.
	site := serveOn(ctx, t, loopback, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Disposition", "attachment; filename=control.txt")
		_, _ = w.Write([]byte("control"))
	}))
	url := site.URL + "/control"
	c.send(ctx, t, "Target.createTarget", map[string]any{keyURL: url}, nil)
	wait, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for len(c.downloads) == 0 {
		select {
		case <-wait.Done():
			t.Fatal("no positive download control")
		case <-tick.C:
			c.send(wait, t, "Browser.getVersion", nil, nil)
		}
	}
	if !slices.Equal(c.downloads, []string{url}) {
		t.Fatalf("LEAK: expected only native control, got %q", c.downloads)
	}
	t.Log("no native agent download; unrelated tab control observed")
}
