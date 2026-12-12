package web_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// A picture sent alone to a running turn (no words, a file note for the
// model) leaves no bubble that reads as still sending once the turn read
// it. testdata/imgsteer/run.js drives the real page on a phone in headless
// Chrome and in headless Firefox. Each skips where node or its browser is missing.
func TestPictureSteersLeaveNoPendingBubbleChrome(t *testing.T) {
	t.Parallel()
	pictureSteer(t, chromePath(t))
}

func TestPictureSteersLeaveNoPendingBubbleFirefox(t *testing.T) {
	t.Parallel()
	pictureSteer(t, firefoxPath(t))
}

// titleSteeringPics is the chat the steers go to.
const titleSteeringPics = "Steering"

func pictureSteer(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	e.gw.QueueWhileRunning = true
	turns := func(id string) []map[string]any {
		ms := make([]map[string]any, 0, 12)
		for i := range 6 {
			ms = append(ms, map[string]any{kRole: roleUser, kText: fmt.Sprintf("%s question %d", id, i)},
				map[string]any{kRole: roleAssistant, kText: strings.Repeat(fmt.Sprintf("%s answer %d. ", id, i), 6)})
		}
		return ms
	}
	e.gw.AddSession(&gatewaytest.Session{ID: chatWork, Title: titleSteeringPics, Live: true, StartedAt: 900, Messages: turns(chatWork)})
	e.gw.AddSession(&gatewaytest.Session{ID: "batch", Title: "Batch", Live: true, StartedAt: 800, Messages: turns("batch")})
	e.gw.AddSession(&gatewaytest.Session{ID: chatElsewhere, Title: titleOther, Live: true, StartedAt: 700, Messages: turns(chatElsewhere)})
	// The page's driver asks for a turn to start or end; the gateway does it
	// outside the request, as Hermes does on its own.
	type ask struct {
		verb, chat string
		done       chan struct{}
	}
	asks := make(chan ask)
	go func() {
		for a := range asks {
			if a.verb == pokeStart {
				e.gw.StartElsewhere(a.chat, "tui-"+a.chat, "long job in "+a.chat, false, true)
			} else {
				e.gw.FinishTurn(a.chat)
			}
			close(a.done)
		}
	}()
	t.Cleanup(func() { close(asks) })
	poke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if len(parts) != 2 || (parts[0] != pokeStart && parts[0] != "finish") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		a := ask{verb: parts[0], chat: parts[1], done: make(chan struct{})}
		asks <- a
		<-a.done
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(poke.Close)
	prof := t.TempDir()
	out, err := browserCmd(t.Context(), t, node, filepath.Join("testdata", "imgsteer", "run.js"), bin, e.url, prof, poke.URL).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if os.Getenv("IMGSTEER_DEBUG") != "" {
		t.Logf("%s", out)
	}
}
