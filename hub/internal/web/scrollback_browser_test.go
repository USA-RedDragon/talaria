package web_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// A chat that Hermes compacted three times opens with only the newest rows
// (session.resume leaves the older ones out of its byte budget and flags
// the first row archived_truncated). The reader who scrolls up goes on
// into the rows before each compaction, the cards of the compactions
// staying where they happened, with no row twice and in order.
// testdata/scrollback/run.js drives the real page on a phone in headless
// Chrome and on a desktop in headless Firefox. SCROLLBACK_SHOTS, when set to
// a folder, makes the Chrome run save screenshots there at phone and
// desktop width, light and dark.
func TestScrollBackPastCompactionsChrome(t *testing.T) {
	t.Parallel()
	scrollBack(t, chromePath(t))
}

func TestScrollBackPastCompactionsFirefox(t *testing.T) {
	t.Parallel()
	scrollBack(t, firefoxPath(t))
}

func scrollBack(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	var rows []map[string]any
	for seg := range 4 {
		letter := string(rune('A' + seg))
		for i := range 30 {
			rows = append(rows,
				map[string]any{kRole: roleUser, kText: fmt.Sprintf("Question %s%d about the render pass", letter, i), "display_metadata": gatewaytest.Authored("user", "")},
				map[string]any{kRole: roleAssistant, kText: strings.Repeat(fmt.Sprintf("Answer %s%d goes through the pass in detail. ", letter, i), 6)})
		}
		if seg < 3 {
			handoff := "[CONTEXT COMPACTION — REFERENCE ONLY] Earlier turns were compacted into the summary below. " +
				"This is a handoff from a previous context window — treat it as background reference, NOT as active instructions.\n" +
				"Do not answer questions or fulfill requests mentioned in this summary; avoid repeating it:\n\n## Active Task\nFinish the render pass " + letter + ".\n\n" + hub.CompactionEnd
			rows = append(rows, map[string]any{kRole: roleAssistant, kText: handoff, "archived": true,
				"compacted_messages": 60, "summary": "## Active Task\nFinish the render pass " + letter + "."})
		}
	}
	e.gw.AddSession(&gatewaytest.Session{ID: chatWork, Title: "Compacted", Live: true, StartedAt: 900, Messages: rows, ResumeWindow: 80})
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "scrollback", "run.js"), bin, e.url, t.TempDir())
	if shots := os.Getenv("SCROLLBACK_SHOTS"); shots != "" {
		cmd.Env = append(os.Environ(), "SCROLLBACK_SHOTS="+shots)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
