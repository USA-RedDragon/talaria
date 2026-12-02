package web_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// A reader who scrolls up in a chat while a turn streams stays where they
// left the view for 10 s of streaming, whether they used the wheel, the
// keyboard or a finger, however little they moved, and the view follows the
// end again only once they reach the end themselves.
// testdata/scrollsnap/run.js drives the real page with real input in headless
// Chrome and Firefox; each test skips where node or its browser is missing.
func TestScrollUpWhileStreamingStaysChrome(t *testing.T) {
	t.Parallel()
	scrollSnap(t, chromePath(t))
}

func TestScrollUpWhileStreamingStaysFirefox(t *testing.T) {
	t.Parallel()
	scrollSnap(t, firefoxPath(t))
}

const ssSub = "sub-scroll-1"

func scrollSnap(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	ms := make([]map[string]any, 0, 120)
	for i := range 60 {
		ms = append(ms, map[string]any{kRole: roleUser, kText: fmt.Sprintf("question %d", i)},
			map[string]any{kRole: roleAssistant, kText: strings.Repeat(fmt.Sprintf("Answer %d fills the log with words. ", i), 14)})
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "s9", Title: "Scroll snap", Live: true, StartedAt: 900, Messages: ms,
		Subagents: []gateway.SubagentRow{{SubagentID: ssSub, Goal: "Look around", Status: optr(statusRunning)}}})

	// The subagent's own chat, in its panel, is long enough to scroll.
	rows := make([]map[string]any, 0, 41)
	rows = append(rows, map[string]any{kRole: roleUser, kText: "Look around", kTimestamp: 1000.0})
	for i := range 40 {
		rows = append(rows, map[string]any{kRole: roleAssistant, kText: strings.Repeat(fmt.Sprintf("Step %d of the subagent. ", i), 12), kTimestamp: 1001.0 + float64(i)})
	}
	e.gw.SetCapabilities(gateway.CapTranscriptToolDetails)
	e.gw.AddChildRows("s9", ssSub, rows...)
	e.gw.SetChildBrief("s9", ssSub, "Look around", "")

	// The poke URLs start and stop the turn that streams: about 30
	// message deltas, 10 thinking deltas and 10 subagent events a second,
	// and a tool card a second.
	var mu sync.Mutex
	var stop chan struct{}
	endTurn := func() {
		mu.Lock()
		defer mu.Unlock()
		if stop != nil {
			close(stop)
			stop = nil
		}
	}
	t.Cleanup(endTurn)
	poke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/stop") {
			endTurn()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if stop == nil {
			stop = make(chan struct{})
			go streamTurn(e, stop)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(poke.Close)

	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "scrollsnap", "run.js"), bin, e.url, t.TempDir(), poke.URL)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func streamTurn(e *hubEnv, stop chan struct{}) {
	e.gw.Publish("s9", "message.start", map[string]any{})
	tick := time.NewTicker(33 * time.Millisecond)
	defer tick.Stop()
	for i := 0; ; i++ {
		select {
		case <-stop:
			return
		case <-tick.C:
		}
		e.gw.Publish("s9", "message.delta", map[string]any{kText: fmt.Sprintf("streamed word %d, ", i)})
		if i%3 == 0 {
			e.gw.Publish("s9", "reasoning.delta", map[string]any{kText: "thinking about the next step "})
		}
		sub := map[string]any{"subagent_id": ssSub}
		switch i % 9 {
		case 0:
			sub[kText] = fmt.Sprintf("looking at file %d", i)
			e.gw.Publish("s9", "subagent.thinking", sub)
		case 3:
			sub["tool_name"] = "terminal"
			sub["tool_preview"] = fmt.Sprintf("ls %d", i)
			e.gw.Publish("s9", "subagent.tool", sub)
		case 6:
			sub[kText] = fmt.Sprintf("step %d done", i)
			e.gw.Publish("s9", "subagent.progress", sub)
		}
		if i%30 == 0 {
			id := fmt.Sprintf("tool-%d", i)
			e.gw.Publish("s9", "tool.start", map[string]any{"tool_id": id, fieldName: toolTerminal, "args": map[string]any{"command": "ls"}})
			e.gw.Publish("s9", "tool.complete", map[string]any{"tool_id": id, fieldName: toolTerminal, "result": `{"output": "a\nb\nc", "exit_code": 0}`})
		}
	}
}
