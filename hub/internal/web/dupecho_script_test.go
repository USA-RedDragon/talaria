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

// A message sent while a turn runs, which runs as the next turn when the
// steer finds the first turn over, shows once, and a steer sent after it
// does not bring it back: not live, not after a reload, not when a later
// tool round reads the steer. testdata/dupecho/run.js drives the real page
// on a phone in headless Chrome and in headless Firefox. Each skips where
// node or its browser is missing.
func TestFirstMessageShowsOnceAfterSteerChrome(t *testing.T) {
	t.Parallel()
	dupEcho(t, chromePath(t))
}

func TestFirstMessageShowsOnceAfterSteerFirefox(t *testing.T) {
	t.Parallel()
	dupEcho(t, firefoxPath(t))
}

func dupEcho(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	e.gw.QueueWhileRunning = true
	e.gw.RealRows = true
	e.gw.AddSession(&gatewaytest.Session{ID: "dup", Title: "Dup chat", Live: true, StartedAt: 900,
		SteerRow: func(texts []string) map[string]any {
			// A steer row as Hermes stores it: the typed words in its authorship.
			return map[string]any{kRole: roleUser, keyDisplayKind: "steer",
				fieldContent:   gatewaytest.SteerOpen + "\n" + strings.Join(texts, "\n") + "\n" + gatewaytest.SteerClose,
				keyDisplayMeta: map[string]any{keyAuthorship: map[string]any{"by": "user", "typed_text": strings.Join(texts, "\n")}}}
		},
		Messages: []map[string]any{{kRole: roleUser, kText: "earlier"}, {kRole: roleAssistant, kText: "earlier answer"}}})
	type ask struct {
		parts []string
		done  chan struct{}
	}
	asks := make(chan ask)
	go func() {
		for a := range asks {
			switch a.parts[0] {
			case pokeStart:
				e.gw.StartElsewhere(a.parts[1], "tui-"+a.parts[1], "long job", false, true)
			case pokeScript:
				e.gw.SteerScript(gatewaytest.SteerEnded)
			case stepTool:
				e.gw.ToolRound(a.parts[1], a.parts[2], "agent_send")
			}
			close(a.done)
		}
	}()
	t.Cleanup(func() { close(asks) })
	poke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
		switch {
		case len(parts) == 2 && (parts[0] == pokeStart || parts[0] == pokeScript):
		case len(parts) == 3 && parts[0] == stepTool:
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		a := ask{parts: parts, done: make(chan struct{})}
		asks <- a
		<-a.done
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(poke.Close)
	out, err := browserCmd(t.Context(), t, node, filepath.Join("testdata", "dupecho", "run.js"), bin, e.url, t.TempDir(), poke.URL).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if os.Getenv("DUPECHO_DEBUG") != "" {
		t.Logf("%s", out)
	}
}

const (
	keyAuthorship = "authorship"
	pokeScript    = "script"
)
