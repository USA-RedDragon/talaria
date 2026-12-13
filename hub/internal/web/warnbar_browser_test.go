package web_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// A warning Hermes sends in a status.update (level "warn") shows in the
// page's top bar, where it stays through the status words that follow; a
// status.update with no level is progress and stays in the status line under
// the chat. testdata/warnbar/run.js drives the real page in headless Chrome
// (a phone) or Firefox (a desktop). WARNBAR_SHOTS, when set to a folder,
// makes the Chrome run save screenshots there at phone and desktop width,
// light and dark.
func TestWarningShowsInTheTopBarChrome(t *testing.T) {
	t.Parallel()
	warningInTopBar(t, chromePath(t))
}

func TestWarningShowsInTheTopBarFirefox(t *testing.T) {
	t.Parallel()
	warningInTopBar(t, firefoxPath(t))
}

func warningInTopBar(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	e.gw.AddSession(&gatewaytest.Session{ID: chatWork, Title: "Warned", Live: true, Running: true, StartedAt: 900,
		Messages: []map[string]any{
			{kRole: roleUser, kText: "start", "display_metadata": gatewaytest.Authored("user", "")},
			{kRole: roleAssistant, kText: "Working on it."}}})
	poke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch strings.TrimPrefix(r.URL.Path, "/") {
		case "status":
			p := map[string]any{"kind": q.Get("kind"), "text": q.Get("text")}
			if l := q.Get("level"); l != "" {
				p["level"] = l
			}
			e.gw.Publish(chatWork, "status.update", p)
		case "thinking":
			e.gw.Publish(chatWork, "thinking.delta", map[string]any{"text": q.Get("text")})
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(poke.Close)
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "warnbar", "run.js"), bin, e.url, t.TempDir(), poke.URL)
	if shots := os.Getenv("WARNBAR_SHOTS"); shots != "" {
		cmd.Env = append(os.Environ(), "WARNBAR_SHOTS="+shots)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
