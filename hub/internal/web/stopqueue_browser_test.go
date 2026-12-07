package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// stopChat is the running chat the Stop-queue browser tests share.
const stopChat = "run"

// Stop never loses messages queued behind the running turn: three sent
// behind it come back in the message box in the order sent, once each, on
// the desktop and the phone layout, with or without a reload between the
// sending and the Stop, whether Hermes takes the queue back with the Stop
// (withdrawn_inputs) or the page cancels each queued message itself.
func TestStopKeepsQueuedMessagesChrome(t *testing.T) {
	t.Parallel()
	for _, layout := range []string{"desktop", "phone"} {
		for _, reload := range []string{"stay", "reload"} {
			for _, withdraw := range []bool{true, false} {
				name := layout + "/" + reload
				if withdraw {
					name += "/withdrawn"
				} else {
					name += "/cancelled"
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					node, err := exec.LookPath("node")
					if err != nil {
						t.Skip("node is not installed")
					}
					chrome := chromePath(t)
					e := setup(t)
					e.gw.QueueWhileRunning, e.gw.WithdrawOnStop = true, withdraw
					e.gw.AddSession(&gatewaytest.Session{ID: stopChat, Title: "Queued behind a turn", Live: true, StartedAt: 900})
					out, err := browserCmd(t.Context(), t, node, filepath.Join("testdata", "stopqueue", "run.js"), chrome, e.url, t.TempDir(), layout, reload).CombinedOutput()
					if err != nil {
						t.Fatalf("%v\n%s", err, out)
					}
					time.Sleep(200 * time.Millisecond)
					s, _ := e.gw.Session(stopChat)
					for _, m := range s.Messages {
						if txt, _ := m[kText].(string); txt == "queued one" || txt == "queued two" || txt == "queued three" {
							t.Fatalf("Hermes ran a message the user took back: %v", m)
						}
					}
					if s.Running || len(s.Pending) != 0 {
						t.Fatalf("after Stop: running %v, pending %v", s.Running, s.Pending)
					}
				})
			}
		}
	}
}
