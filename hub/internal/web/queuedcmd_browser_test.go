package web_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// /compress sent while a turn runs is held by the hub, not the page: after a
// reload the chat still shows the command and its note, the message box is
// empty, and when the turn ends exactly one compaction runs.
// testdata/queuedcmd/run.js drives the real page. QUEUEDCMD_SHOTS=dir saves
// screenshots (Chrome).
func TestQueuedCompressSurvivesReloadChrome(t *testing.T) {
	t.Parallel()
	queuedCompress(t, chromePath(t))
}

func TestQueuedCompressSurvivesReloadFirefox(t *testing.T) {
	t.Parallel()
	queuedCompress(t, firefoxPath(t))
}

func queuedCompress(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	e.gw.AddSession(&gatewaytest.Session{ID: "q1", Title: "Queued chat", Live: true, Running: true, StartedAt: 800,
		Messages: []map[string]any{{kRole: roleUser, kText: textHello}, {kRole: roleAssistant, kText: "hello again"}}})
	prof := t.TempDir()
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "queuedcmd", "run.js"), bin, e.url, prof)
	cmd.Env = os.Environ()
	go func() {
		if waitFile(t, filepath.Join(prof, "finish")) {
			e.gw.FinishReply("q1", "done")
		}
	}()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	time.Sleep(500 * time.Millisecond)
	if got := e.gw.Compressions(); len(got) != 1 {
		t.Fatalf("compressions = %q, want exactly one", got)
	}
}
