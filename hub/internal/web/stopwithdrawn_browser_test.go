package web_test

import (
	"bufio"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// Stop puts every message it took back in the message box: those this page
// sent, a message another client posted, and one the gateway queued that no
// stream told the hub about. testdata/stopwithdrawn/run.js drives the real
// page in headless Chrome and Firefox.
func TestStopRestoresMessagesFromEverywhereChrome(t *testing.T) {
	t.Parallel()
	stopRestoresEverything(t, chromePath(t))
}

func TestStopRestoresMessagesFromEverywhereFirefox(t *testing.T) {
	t.Parallel()
	stopRestoresEverything(t, firefoxPath(t))
}

func stopRestoresEverything(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	e.gw.QueueWhileRunning, e.gw.WithdrawOnStop = true, true
	e.gw.AddSession(&gatewaytest.Session{ID: stopChat, Title: "Long turn", Live: true, Running: true, StartedAt: 900,
		Messages: []map[string]any{{kRole: roleUser, kText: "Work on it for a while."}}})
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "stopwithdrawn", "run.js"), bin, e.url, t.TempDir())
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = testWriter{t}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(out)
	for sc.Scan() {
		if sc.Text() == "page-waits" {
			break
		}
	}
	e.gw.QueueSilently(stopChat, "sub-phone", "typed on the phone")
	_, _ = in.Write([]byte("go\n"))
	for sc.Scan() {
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%v", err)
	}
	time.Sleep(200 * time.Millisecond)
	s, _ := e.gw.Session(stopChat)
	if s.Running || len(s.Pending) != 0 {
		t.Fatalf("after Stop: running %v, pending %v", s.Running, s.Pending)
	}
	for _, m := range s.Messages {
		if txt, _ := m[kText].(string); txt == "own queued message" || txt == "message from a second tab" || txt == "typed on the phone" {
			t.Fatalf("Hermes ran a message the Stop took back: %v", m)
		}
	}
}
