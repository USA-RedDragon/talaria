package web_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// A tool output that the chat no longer has shows inline in its card, and a
// fetch the reader did not ask for (the page opening a card again after a
// redraw) never raises a toast. testdata/toolgone/run.js drives the real page
// in Chrome and Firefox.
func TestMissingToolOutputRaisesNoToastChrome(t *testing.T) {
	t.Parallel()
	missingToolOutput(t, chromePath(t))
}

func TestMissingToolOutputRaisesNoToastFirefox(t *testing.T) {
	t.Parallel()
	missingToolOutput(t, firefoxPath(t))
}

func missingToolOutput(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	whole := strings.Repeat("line of build output\n", 4000)
	call := map[string]any{"id": "g1", fnKey: map[string]any{fieldName: toolTerminal, ilArgs: `{"command":"make"}`}}
	e.gw.AddSession(&gatewaytest.Session{ID: "gone", Title: "Gone", Live: true, StartedAt: 800, Messages: []map[string]any{
		{kRole: roleUser, kText: "build it"},
		{kRole: roleAssistant, kText: "", kCalls: []any{call}},
		{kRole: stepTool, kCallID: "g1", fieldName: toolTerminal, kText: `{"output": ` + mustJSON(t, whole) + `, "exit_code": 0}`},
	}})
	dir := t.TempDir()
	// The script asks for a redraw by writing a file. A gateway restart makes
	// the hub send a new snapshot, but when the hub notices the drop depends on
	// load, so the restart repeats until the script is done.
	done := make(chan struct{})
	defer close(done)
	go func() {
		for {
			select {
			case <-done:
				return
			case <-t.Context().Done():
				return
			case <-time.After(500 * time.Millisecond):
			}
			if _, err := os.Stat(filepath.Join(dir, "drop")); err == nil {
				e.gw.DropConnections()
				e.gw.FinishRestart()
			}
		}
	}()
	out, err := browserCmd(t.Context(), t, node, filepath.Join("testdata", "toolgone", "run.js"), bin, e.url, dir).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
