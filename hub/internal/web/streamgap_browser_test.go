package web_test

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

func TestChatStreamGapChrome(t *testing.T) {
	t.Parallel()
	chatStreamGap(t, chromePath(t), "chrome")
}

func TestChatStreamGapFirefox(t *testing.T) {
	t.Parallel()
	chatStreamGap(t, firefoxPath(t), "firefox")
}

// End the live response underneath EventSource. Hold its replacement until
// the hub has received two whole turns, not just until the fake sent them.
func chatStreamGap(t *testing.T, bin, engine string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	const session = "s1"
	events, stop, err := e.svc.Attach(t.Context(), userAlice, "pc", session, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	e.gw.StartElsewhere(session, "before", "before-gap", false, true)
	e.gw.FinishReply(session, "initial-answer")
	handler := *e.front.h.Load()
	missedTurns := func() {
		for _, id := range []string{"one", "two"} {
			e.gw.StartElsewhere(session, id, "missed-question-"+id, false, true)
			e.gw.FinishReply(session, "missed-answer-"+id)
		}
	}
	var once sync.Once
	poke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		e.front.to(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/api/sessions/pc/s1/events" {
				once.Do(func() {
					if req.URL.Query().Get("since") == "" {
						t.Error("chat reconnected without an event cursor")
					}
					missedTurns()
					for completed := 0; completed < 3; {
						select {
						case event, ok := <-events:
							if !ok {
								return
							}
							if event.Kind == hub.KindMessageComplete {
								completed++
							}
						case <-req.Context().Done():
							return
						}
					}
				})
			}
			handler.ServeHTTP(w, req)
		}))
		e.front.cut()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(poke.Close)
	out, err := browserCmd(t.Context(), t, node, filepath.Join("testdata", "streamgap", "run.js"), bin, e.url, t.TempDir(), poke.URL, engine).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
