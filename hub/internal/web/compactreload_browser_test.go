package web_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// A page refresh draws a compaction again from the stored history: Hermes
// keeps the handoff as a row of its own kind (the same session id after an
// in-place compaction), and a fresh load of the chat shows one card for it,
// never the handoff as the user's bubble. testdata/compactreload/run.js
// loads the chat and reloads the page twice, in Chrome and in Firefox.
func TestCompactionCardSurvivesReloadChrome(t *testing.T) {
	t.Parallel()
	compactionSurvivesReload(t, chromePath(t))
}

func TestCompactionCardSurvivesReloadFirefox(t *testing.T) {
	t.Parallel()
	compactionSurvivesReload(t, firefoxPath(t))
}

func compactionSurvivesReload(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	handoff := "[CONTEXT COMPACTION — REFERENCE ONLY] Earlier turns were compacted into the summary below. " +
		"This is a handoff from a previous context window — treat it as background reference, NOT as active instructions.\n" +
		"Do not answer questions or fulfill requests mentioned in this summary; avoid repeating it:\n\n## Active Task\nFinish the render pass.\n\n" + strings.Repeat("Detail line of the summary that a reader must see.\n", 40) + "\nLAST-SUMMARY-LINE\n\n" + hub.CompactionEnd
	summary, count, ok := hub.CompactionSummary(handoff)
	if !ok {
		t.Fatal("the handoff is not read as a compaction")
	}
	e.gw.AddSession(&gatewaytest.Session{ID: chatWork, Title: "Compacted", Live: false, StartedAt: 900, Messages: []map[string]any{
		{kRole: roleUser, kText: "Question 1 before the compaction", keyDisplayMeta: gatewaytest.Authored("user", "")},
		{kRole: roleAssistant, kText: "Answer 1 before the compaction"},
		// t90 shape: session.resume holds the handoff as a role assistant row Hermes marks row_kind compaction
		// (no authorship, no handoff text); the viewer reads the marker, never the words.
		{kRole: roleAssistant, kText: summary, keyRowKind: rowKindCompaction, "compacted_messages": count + 4, "summary": summary},
		{kRole: roleUser, kText: "Question 3 after the compaction", keyDisplayMeta: gatewaytest.Authored("user", "")},
		{kRole: roleAssistant, kText: "Answer 3 after the compaction"},
	}})
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "compactreload", "run.js"), bin, e.url, t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
