package web_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/device/devicetest"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

const (
	tidyKind        = "leftovers_review"
	tidyChatIdle    = "t-idle"
	tidyChatBusy    = "t-busy"
	tidyChatDone    = "t-done"
	tidyChatError   = "t-error"
	tidyChatRunning = "t-running"
	tidyBig         = 412 * mib
	tidyReason      = "Mockup the user asked to keep."
)

// tidyFixture is five chats' leftovers: one to tidy now, one whose review
// is held, one whose review ends with three deleted and one kept, one whose
// computer is offline, and one that runs a turn.
func tidyFixture(now time.Time) []devicetest.Leftover {
	at := func(d time.Duration) float64 { return float64(now.Add(-d).Unix()) }
	kept := userKeep
	item := func(chat, title, path string, size int64, age time.Duration, by, tool, cmd string) devicetest.Leftover {
		return devicetest.Leftover{Chat: chat, SessionID: chat, ChatTitle: title, Path: path, Size: size, Time: at(age), ByName: by,
			Tool: tool, Command: cmd, Machine: pcName}
	}
	home := "/home/reddragon/"
	out := []devicetest.Leftover{
		item(tidyChatIdle, "Fix flux reconcile loop", home+"Projects/flux/scratch/render-out", tidyBig, 3*time.Hour, "render manifests", toolTerminal, "flux build"),
		item(tidyChatIdle, "Fix flux reconcile loop", home+".cache/flux-diff.patch", 38*1024, 3*time.Hour, "", toolTerminal, "git diff"),
		item(tidyChatIdle, "Fix flux reconcile loop", home+"Projects/flux/notes.md", 2048, 24*time.Hour, "", "write_file", ""),
		item(tidyChatBusy, "Hub leftovers manager", home+".cache/hx-leftmgr/talaria", 1400*mib, 5*time.Hour, "hub UI worktree", toolTerminal, "git worktree add"),
		item(tidyChatBusy, "Hub leftovers manager", home+"Projects/.hermes/mockups/old-v1.html", 61*1024, 6*time.Hour, "mockup v1", "write_file", ""),
		item(tidyChatDone, "Kicad board review", home+"kicad/out/a.zip", 200*mib, 2*time.Hour, "", toolTerminal, "zip"),
		item(tidyChatDone, "Kicad board review", home+"kicad/out/b.zip", 300*mib, 2*time.Hour, "", toolTerminal, "zip"),
		item(tidyChatDone, "Kicad board review", home+"kicad/out/c.zip", 150*mib, 2*time.Hour, "", toolTerminal, "zip"),
		item(tidyChatDone, "Kicad board review", home+"kicad/out/gerbers.zip", 4*mib, 48*time.Hour, "", toolTerminal, "zip"),
		item(tidyChatError, "Audio crackle on chain 2", home+"captures/chain2-0412.wav", 310*mib, 24*time.Hour, "capture run", toolTerminal, "arecord"),
		item(tidyChatRunning, "Docs rewrite", home+"Projects/docs/build", 128*mib, 4*time.Hour, "", toolTerminal, "mkdir -p build"),
	}
	out[2].User = &kept
	out[8].User = &kept
	return out
}

// tidyEffect is what a chat's agent does in its review: it deletes what is
// 100 MiB or more and keeps the rest, with a reason, as the agent's decision
// (not the user's mark).
func tidyEffect(items []devicetest.Leftover, chat string) []devicetest.Leftover {
	var out []devicetest.Leftover
	for _, it := range items {
		if it.Chat == chat && it.Size >= 100*mib {
			continue
		}
		if it.Chat == chat && it.User == nil {
			it.Decision = &devicetest.LeftoverDecision{Action: "keep", Reason: tidyReason}
		}
		out = append(out, it)
	}
	return out
}

// The Leftovers page's Tidy up in the real page: a chat's group goes from
// idle to reviewing to "Deleted N, kept N", a chat that runs a turn shows
// that its review is queued and no error, and an error offers Retry.
// testdata/tidyui/run.js drives both browsers; the test plays the agents.
// TIDY_SHOTS=dir saves the screenshots (Chrome).
func TestLeftoversTidyChrome(t *testing.T) {
	t.Parallel()
	tidyUI(t, chromePath(t))
}

func TestLeftoversTidyFirefox(t *testing.T) {
	t.Parallel()
	tidyUI(t, firefoxPath(t))
}

func tidyUI(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e, plugin := setupLeftovers(t)
	e.gw.HoldTurns = true
	for i, c := range []struct {
		id, title string
		running   bool
	}{{tidyChatIdle, "Fix flux reconcile loop", false}, {tidyChatBusy, "Hub leftovers manager", false}, {tidyChatDone, "Kicad board review", false},
		{tidyChatError, "Audio crackle on chain 2", false}, {tidyChatRunning, "Docs rewrite", true}} {
		e.gw.AddSession(&gatewaytest.Session{ID: c.id, Title: c.title, Live: true, Running: c.running, StartedAt: float64(900 - i),
			Messages: []map[string]any{{kRole: roleUser, kText: "go"}, {kRole: roleAssistant, kText: qDone}}})
	}
	plugin.SetLeftovers(tidyFixture(time.Now()))
	plugin.LeftoverOffline(tidyChatError)
	prof := t.TempDir()
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "tidyui", "run.js"), bin, e.url, prof)
	cmd.Env = os.Environ()
	if shots := os.Getenv("TIDY_SHOTS"); shots != "" {
		cmd.Env = append(cmd.Env, "TIDY_SHOTS="+shots)
	}
	// The page asks for what the agents do by writing cmd-N: "turn <chat>"
	// ends the chat's own turn, "review <chat>" ends its review turn after
	// the agent deleted what it deletes, "online <chat>" brings its computer
	// back.
	go func() {
		for n := 1; ; n++ {
			if !waitFile(t, filepath.Join(prof, fmt.Sprintf("cmd-%d", n))) {
				return
			}
			raw, _ := os.ReadFile(filepath.Join(prof, fmt.Sprintf("cmd-%d", n)))
			verb, chat, _ := strings.Cut(strings.TrimSpace(string(raw)), " ")
			switch verb {
			case "turn":
				e.gw.FinishReply(chat, qDone)
			case "review":
				// The review turn ends only after the hub has sent its prompt;
				// the page shows "Reviewing" before that. Ending the turn
				// before the review went out would leave the review running
				// for ever: wait for it as long as the test runs, and let the
				// page's wait (CDP_TIMEOUT_MS) report one that never comes.
				for t.Context().Err() == nil && !reviewSent(e.gw, chat) {
					time.Sleep(25 * time.Millisecond)
				}
				if t.Context().Err() != nil {
					return
				}
				plugin.SetLeftovers(tidyEffect(plugin.Leftovers(), chat))
				e.gw.FinishTurn(chat)
			case "online":
				plugin.LeftoverOnline(chat)
			}
			_ = os.WriteFile(filepath.Join(prof, fmt.Sprintf("ack-%d", n)), []byte("1"), 0o600)
		}
	}()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	// Every review went to its chat as Hermes' own injected message, once.
	submits := 0
	for _, c := range e.gw.Calls() {
		if c.Method == gateway.MethodPromptSubmit {
			if c.Params["injected_kind"] != tidyKind || c.Params["text"] != devicetest.TidyText {
				t.Fatalf("a prompt that is not the review: %+v", c.Params)
			}
			submits++
		}
	}
	if submits != 4 {
		t.Fatalf("%d reviews submitted, want 4 (busy, done, error after its retry, running)", submits)
	}
	for _, id := range []string{tidyChatBusy, tidyChatDone, tidyChatError, tidyChatRunning} {
		s, _ := e.gw.Session(id)
		var found bool
		for _, m := range s.Messages {
			if m[kText] == devicetest.TidyText {
				found = true
				dm, _ := m[keyDisplayMeta].(map[string]any)
				a, _ := dm["authorship"].(map[string]any)
				if a["by"] != "hermes" || a["kind"] != tidyKind {
					t.Fatalf("%s: the review row is %+v, not Hermes' injected message", id, m)
				}
			}
		}
		if !found {
			t.Fatalf("%s: no review row in %+v", id, s.Messages)
		}
	}
}

// reviewSent reports whether the hub has submitted a review prompt to chat.
func reviewSent(gw *gatewaytest.Gateway, chat string) bool {
	for _, c := range gw.Calls() {
		if c.Method == gateway.MethodPromptSubmit && c.Params["session_id"] == chat && c.Params["injected_kind"] == tidyKind {
			return true
		}
	}
	return false
}
