package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// Stop takes back the messages the turn has not read: the message box holds
// them again, and Hermes never runs them afterward.
func TestStopTakesBackUnreadMessagesChrome(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	chrome := chromePath(t)
	e := setup(t)
	e.gw.QueueWhileRunning = true
	e.gw.AddSession(&gatewaytest.Session{ID: stopChat, Title: "Long turn", Live: true, Running: true, StartedAt: 900,
		Messages: []map[string]any{{kRole: roleUser, kText: "Work on it for a while."}}})
	before := e.gw.Submits()
	out, err := browserCmd(t.Context(), t, node, filepath.Join("testdata", "stoprecall", "run.js"), chrome, e.url, t.TempDir()).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	time.Sleep(200 * time.Millisecond)
	s, _ := e.gw.Session(stopChat)
	for _, m := range s.Messages {
		if txt, _ := m[kText].(string); txt == "first unread message" || txt == "second unread message" {
			t.Fatalf("Hermes ran a message the user took back: %v", m)
		}
	}
	if s.Running || len(s.Pending) != 0 {
		t.Fatalf("after Stop: running %v, pending %v", s.Running, s.Pending)
	}
	if got := e.gw.Submits() - before; got != 2 {
		t.Fatalf("%d submits, want the two messages only", got)
	}
}
