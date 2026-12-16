package web_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// With the on-screen keyboard open, a finger that drags on the message box,
// the to-do strip or the log (at its top and at its end, past the end too)
// moves only the log: the page itself never scrolls or pans, the header and
// the log stay on screen and the message box stays right above the keyboard,
// while new rows stream in. testdata/kbdlayout/run.js drives the real page:
// Chrome on a phone and Firefox on a narrow window. KBD_SHOTS, when set to a
// folder, makes the Chrome run save screenshots there.
func TestKeyboardDragNeverMovesThePageChrome(t *testing.T) {
	t.Parallel()
	kbdLayout(t, chromePath(t), "resize")
}

// The keyboard covers the window instead of resizing it: the visual viewport
// is smaller than the layout viewport and a drag pans it.
func TestKeyboardOverlayDragNeverMovesThePageChrome(t *testing.T) {
	t.Parallel()
	kbdLayout(t, chromePath(t), "overlay")
}

func TestKeyboardDragNeverMovesThePageFirefox(t *testing.T) {
	t.Parallel()
	kbdLayout(t, firefoxPath(t), "resize")
}

func kbdLayout(t *testing.T, bin, mode string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	ms := make([]map[string]any, 0, 80)
	for i := range 40 {
		ms = append(ms, map[string]any{kRole: roleUser, kText: fmt.Sprintf("question %d", i)},
			map[string]any{kRole: roleAssistant, kText: strings.Repeat(fmt.Sprintf("Answer %d fills the log. ", i), 10)})
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "kb", Title: "Keyboard", Live: true, StartedAt: 900, Messages: ms})
	e.gw.SetTodos("kb", []gateway.TodoItem{
		{ID: "a", Content: "Approval fixes: review retry", Status: todoProg},
		{ID: "b", Content: "Second step", Status: todoPending},
	}, false)
	prof := t.TempDir()
	start := filepath.Join(prof, "go")
	stop := filepath.Join(prof, "stop")
	seen := func(p string) bool { _, err := os.Stat(p); return err == nil }
	go func() {
		for !seen(start) {
			select {
			case <-t.Context().Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
		e.gw.SetRunning("kb", true)
		e.gw.Publish("kb", hub.KindMessageStart, map[string]any{})
		var full strings.Builder
		// A word every 30 ms, a new paragraph now and then, until the page
		// says it is done.
		for i := 0; !seen(stop) && i < 6000; i++ {
			select {
			case <-t.Context().Done():
				return
			case <-time.After(30 * time.Millisecond):
			}
			d := fmt.Sprintf("tok%d ", i)
			if i%25 == 24 {
				d = "\n\n"
			}
			full.WriteString(d)
			e.gw.Publish("kb", hub.KindMessageDelta, map[string]any{kText: d})
		}
		e.gw.FinishReply("kb", full.String())
	}()
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "kbdlayout", "run.js"), bin, e.url, prof, start, stop, mode)
	if shots := os.Getenv("KBD_SHOTS"); shots != "" {
		cmd.Env = append(os.Environ(), "KBD_SHOTS="+shots)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
