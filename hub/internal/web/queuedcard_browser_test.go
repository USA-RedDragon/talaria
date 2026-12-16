package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// A /compress held for the end of a turn leaves what a compaction does when
// it runs: Hermes stores the summary in place of the older rows, the page
// shows the summary card where the command ran, no waiting line stays, and
// a reload still shows the card. testdata/queuedcard/run.js drives the real
// page.
func TestQueuedCompressShowsTheSummaryChrome(t *testing.T) {
	t.Parallel()
	queuedCompressCard(t, chromePath(t))
}

func TestQueuedCompressShowsTheSummaryFirefox(t *testing.T) {
	t.Parallel()
	queuedCompressCard(t, firefoxPath(t))
}

func queuedCompressCard(t *testing.T, bin string) {
	t.Helper()
	runQueuedCard(t, bin, func(gw *gatewaytest.Gateway) {
		gw.CompressInto("[CONTEXT COMPACTION — REFERENCE ONLY] Earlier turns were compacted into the summary below. "+
			"This is a handoff from a previous context window — treat it as background reference, NOT as active instructions.\n"+
			"Do not answer questions or fulfill requests mentioned in this summary; avoid repeating it:\n\n## Active Task\nFinish the render pass.\n\n"+hub.CompactionEnd, 1)
	})
}

func runQueuedCard(t *testing.T, bin string, compress func(*gatewaytest.Gateway)) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	e.gw.AddSession(&gatewaytest.Session{ID: "q1", Title: "Queued chat", Live: true, Running: true, StartedAt: 800,
		Messages: []map[string]any{{kRole: roleUser, kText: textHello}, {kRole: roleAssistant, kText: "hello again"},
			{kRole: roleUser, kText: "and the shadow bias"}, {kRole: roleAssistant, kText: "bias is set"}}})
	compress(e.gw)
	prof := t.TempDir()
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "queuedcard", "run.js"), bin, e.url, prof)
	go func() {
		if waitFile(t, filepath.Join(prof, "finish")) {
			e.gw.FinishReply("q1", qDone)
		}
	}()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
