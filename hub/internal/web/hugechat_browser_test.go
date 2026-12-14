package web_test

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// A chat of 30,000 rows (Jacob's relift chat is that size) opens on its
// newest rows only: the hub asks session.resume for a tail window
// (tail_rows, tail_bytes) and Hermes answers the newest rows with the first
// flagged archived_truncated. The reader who scrolls up gets the earlier
// rows a page at a time from the hub, each once and in order, and a reload
// opens the same tail again. testdata/hugechat/run.js drives the real page
// in headless Chrome (a phone) and headless Firefox (a desktop window).
func TestHugeChatOpensOnItsTailAndPagesUpChrome(t *testing.T) {
	t.Parallel()
	hugeChat(t, chromePath(t))
}

func TestHugeChatOpensOnItsTailAndPagesUpFirefox(t *testing.T) {
	t.Parallel()
	hugeChat(t, firefoxPath(t))
}

const hugeChatPairs = 15000

func hugeChat(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	e.gw.SetCapabilities(gateway.CapResumeTail)
	rows := make([]map[string]any, 0, 2*hugeChatPairs)
	for i := range hugeChatPairs {
		rows = append(rows,
			map[string]any{kRole: roleUser, kText: fmt.Sprintf("Question %d about the relift", i), keyDisplayMeta: gatewaytest.Authored("user", "")},
			map[string]any{kRole: roleAssistant, kText: fmt.Sprintf("Answer %d goes through the relift in detail.", i)})
	}
	e.gw.AddSession(&gatewaytest.Session{ID: chatWork, Title: "Huge", Live: true, StartedAt: 900, Messages: rows})
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "hugechat", "run.js"), bin, e.url, t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// The hub asked for a window on every resume it made, never the whole chat.
	asked := 0
	for _, c := range e.gw.Calls() {
		if c.Method != gateway.MethodSessionResume {
			continue
		}
		asked++
		if c.Params["tail_rows"] != float64(gateway.ResumeTailRows) || c.Params["tail_bytes"] != float64(gateway.ResumeTailBytes) {
			t.Fatalf("session.resume without the tail window: %v", c.Params)
		}
	}
	if asked == 0 {
		t.Fatal("the hub never resumed the chat")
	}
}

// A Hermes that does not list the capability is asked for the whole chat,
// as before (it would refuse a parameter it does not know).
func TestResumeAsksNoWindowOfAHermesWithoutIt(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.gw.AddSession(&gatewaytest.Session{ID: chatWork, Title: "Old", Live: true, StartedAt: 900,
		Messages: []map[string]any{{kRole: roleUser, kText: "hi", keyDisplayMeta: gatewaytest.Authored("user", "")}}})
	c := client(t)
	login(t, e, c)
	_, stop := stream(t, c, e.url+"/api/sessions/pc/work/events", "")
	defer stop()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		for _, call := range e.gw.Calls() {
			if call.Method == gateway.MethodSessionResume {
				if _, ok := call.Params["tail_rows"]; ok {
					t.Fatalf("a window asked of a Hermes without it: %v", call.Params)
				}
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the hub never resumed the chat")
}
