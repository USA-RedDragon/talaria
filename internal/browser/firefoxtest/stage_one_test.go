//go:build linux

package firefoxtest_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	firefox "github.com/USA-RedDragon/talaria/extension"
	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/host"
)

const (
	stageAddress = "127.0.0.1:38471"
	stagePath    = "/stage-one"
	stageURL     = "http://" + stageAddress + stagePath
	stageTitle   = "Talaria stage one"
	stageDenied  = stagePath + "?not-fixture"
	stageBlank   = "about:blank"
)

// TestStageOne runs the same broker calls against each current package. No
// plugin, WebDriver or debugger takes the place of the native messaging path.
func TestStageOne(t *testing.T) {
	t.Parallel()
	engine := os.Getenv("TALARIA_STAGE_ONE")
	if engine == "" {
		t.Skip("set TALARIA_STAGE_ONE to firefox or chromium on the disposable runner")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	serveStageOne(ctx, t)
	b := stageBrowser(ctx, t, engine)
	stageTabs(ctx, t, b)
	var tab tabResult
	call(ctx, t, b, "tab_open", stageVisit(stageURL), &tab)
	if tab.TabID <= 0 || tab.GroupID < 0 || tab.URL != stageURL || tab.Title != stageTitle {
		t.Fatalf("fixture tab: %+v", tab)
	}
	stageTabs(ctx, t, b, tab)
	stageSnapshot(ctx, t, b, tab.TabID)
	if engine == "chromium" {
		checkUnpacked(ctx, t, b, tab)
	}
	call(ctx, t, b, "tab_close", map[string]any{keyTab: tab.TabID}, nil)
	stageTabs(ctx, t, b)
}

func stageBrowser(ctx context.Context, t *testing.T, engine string) *broker.Broker {
	t.Helper()
	switch engine {
	case "firefox":
		b, _ := startFirefox(ctx, t)
		stageStatus(t, b, host.ExtensionID, firefox.Build())
		return b
	case "chromium":
		b := startChromium(ctx, t)
		h := stageStatus(t, b, broker.DiagnosticChromiumID, firefox.ChromiumBuild())
		if h.Engine != engine || h.InstallationID == "" || !slices.Contains(h.Features, "fixture_snapshot") ||
			!slices.Contains(h.Features, "no_webRequestBlocking") || slices.Contains(h.Features, "webRequestBlocking") {
			t.Fatalf("unpacked identity and capabilities: %+v", h)
		}
		return b
	default:
		t.Fatalf("unknown TALARIA_STAGE_ONE %q", engine)
		return nil
	}
}

func stageStatus(t *testing.T, b *broker.Broker, id, build string) broker.Hello {
	t.Helper()
	h, ok := b.Connected()
	if !ok || h.ExtensionID != id || h.HostPID <= 0 || h.Browser == "" || h.Version != e2eExtensionVersion || h.Build == "" || h.Build != build {
		t.Fatalf("native status: connected=%t hello=%+v, want id=%s build=%s", ok, h, id, build)
	}
	t.Logf("native status: %+v", h)
	return h
}

func stageVisit(url string) map[string]any {
	guard := struct {
		Visit []string `json:"visit_hosts"`
		Allow []string `json:"allow"`
	}{Visit: []string{loopback}, Allow: []string{"private " + loopback}}
	return map[string]any{keyURL: url, keyGuard: guard}
}

func stageTabs(ctx context.Context, t *testing.T, b *broker.Broker, want ...tabResult) {
	t.Helper()
	type listedTab struct {
		TabID int    `json:"tab_id"`
		Title string `json:"title"`
		URL   string `json:"url"`
		Agent bool   `json:"agent"`
		Group *int   `json:"group_id"`
	}
	var list struct {
		Tabs []listedTab `json:"tabs"`
	}
	call(ctx, t, b, "tabs_list", map[string]any{}, &list)
	if list.Tabs == nil || len(list.Tabs) != len(want) {
		t.Fatalf("tabs_list: %+v, want %+v", list.Tabs, want)
	}
	for _, expected := range want {
		if !slices.ContainsFunc(list.Tabs, func(tab listedTab) bool {
			return tab.Agent && tab.Group != nil && *tab.Group == expected.GroupID && tab.TabID == expected.TabID &&
				tab.Title == expected.Title && tab.URL == expected.URL
		}) {
			t.Fatalf("tabs_list: %+v, missing grouped tab %+v", list.Tabs, expected)
		}
	}
}

func stageSnapshot(ctx context.Context, t *testing.T, b *broker.Broker, id int) {
	t.Helper()
	var snap struct {
		snapResult
		Title string `json:"title"`
		URL   string `json:"url"`
	}
	call(ctx, t, b, "snapshot", map[string]any{keyTab: id}, &snap)
	if snap.Title != stageTitle || snap.URL != stageURL || refByName(snap.Snapshot, `- button "Stage one button"`) == "" {
		t.Fatalf("fixture snapshot: %+v", snap)
	}
}

func checkUnpacked(ctx context.Context, t *testing.T, b *broker.Broker, original tabResult) {
	t.Helper()
	var blank, loaded tabResult
	call(ctx, t, b, "tab_open", stageVisit(stageBlank), &blank)
	if blank.URL != stageBlank || blank.TabID <= 0 || blank.TabID == original.TabID || blank.GroupID != original.GroupID {
		t.Fatalf("grouped blank tab: %+v, original %+v", blank, original)
	}
	visit := stageVisit(stageURL)
	visit[keyTab] = blank.TabID
	call(ctx, t, b, "navigate", visit, &loaded)
	if loaded.TabID != blank.TabID || loaded.GroupID != blank.GroupID || loaded.URL != stageURL || loaded.Title != stageTitle {
		t.Fatalf("navigate: %+v", loaded)
	}
	stageTabs(ctx, t, b, original, loaded)
	stageSnapshot(ctx, t, b, loaded.TabID)
	// A valid approval for the same host cannot expand the unpacked build's
	// authority. Even a query on the fixture must not reach the server.
	denied := stageVisit("http://" + stageAddress + stageDenied)
	requireMissing(ctx, t, b, "tab_open", denied)
	denied[keyTab] = loaded.TabID
	requireMissing(ctx, t, b, "navigate", denied)
	requireMissing(ctx, t, b, "eval", map[string]any{keyTab: loaded.TabID, "script": "return document.title"})
	stageTabs(ctx, t, b, original, loaded)
	call(ctx, t, b, "tab_close", map[string]any{keyTab: loaded.TabID}, nil)
	stageTabs(ctx, t, b, original)
}

func requireMissing(ctx context.Context, t *testing.T, b *broker.Broker, op string, args any) {
	t.Helper()
	_, err := b.Call(ctx, op, args)
	var failure *broker.Error
	if !errors.As(err, &failure) || failure.Code != "capability_missing" || !strings.Contains(failure.Message, "webRequestBlocking") {
		t.Fatalf("%s: expected missing webRequestBlocking, got %v", op, err)
	}
}

func serveStageOne(ctx context.Context, t *testing.T) {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp4", stageAddress)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'none'")
		w.Header().Set("Cache-Control", "no-store")
		if r.RequestURI == stageDenied {
			t.Error("unpacked extension sent a denied request")
		}
		if r.Method != http.MethodGet || r.Host != stageAddress || r.RequestURI != stagePath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><title>` + stageTitle + `</title><button>Stage one button</button>`))
	})}
	go func() {
		if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
			t.Errorf("fixture server: %v", err)
		}
	}()
	t.Cleanup(func() { _ = srv.Close() })
}
