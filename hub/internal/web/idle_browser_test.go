package web_test

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

// An idle page asks the hub for nothing, and a new release reaches it over its
// stream: with unsent text the page stays, when its tab is hidden it reloads and
// the draft is back. testdata/idle/run.js drives the real page in headless
// Chrome and Firefox.
func TestIdlePageAndReleaseChrome(t *testing.T) {
	t.Parallel()
	idlePage(t, chromePath(t))
}

func TestIdlePageAndReleaseFirefox(t *testing.T) {
	t.Parallel()
	idlePage(t, firefoxPath(t))
}

func idlePage(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setupService(t, func(_ *config.Config, o *web.Options, _ *store.Store) { o.Version = "v-prev" }, func(o *service.Options) {
		o.ListRefreshEvery, o.ListMinGap, o.ListResync = time.Hour, 50*time.Millisecond, time.Hour
	})
	e.gw.PushLists()
	next := e.replicaAt(t, "v-next")
	c := client(t)
	m := login(t, e, c)
	poke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/pin" {
			//nolint:contextcheck // a test double for another tab
			apiJSON(t, c, http.MethodPost, e.url+"/api/sessions/pc/s1/pin", m.CSRF, map[string]bool{keyPinned: true}, nil)
		}
		if r.URL.Path == "/new" {
			e.front.to(next)
			e.front.cut()
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(poke.Close)
	out, err := browserCmd(t.Context(), t, node, filepath.Join("testdata", "idle", "run.js"), bin, e.url, t.TempDir(), poke.URL).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
