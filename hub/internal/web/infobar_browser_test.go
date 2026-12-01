package web_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// The chat settings bar (Model, Thinking and Subagents under the status line)
// stays as the reader left it: closed until they open it, and then closed or
// open in every chat, after a switch and after a reload.
// testdata/infobar/run.js drives the real page: Chrome on a Pixel-sized phone
// and Firefox on a desktop. INFOBAR_SHOTS, when set to a folder, makes the
// Chrome run save screenshots of the closed bar there.
func TestInfoBarStaysAsLeftChrome(t *testing.T) {
	t.Parallel()
	infoBar(t, chromePath(t))
}

func TestInfoBarStaysAsLeftFirefox(t *testing.T) {
	t.Parallel()
	infoBar(t, firefoxPath(t))
}

func infoBar(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	msgs := []map[string]any{{kRole: roleUser, kText: "Hello."}, {kRole: roleAssistant, kText: "Hi."}}
	e.gw.AddSession(&gatewaytest.Session{ID: "s1", Title: "First chat", Live: true, StartedAt: 900, Messages: msgs})
	e.gw.AddSession(&gatewaytest.Session{ID: "s2", Title: "Second chat", Live: true, StartedAt: 800, Messages: msgs})
	prof := t.TempDir()
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "infobar", "run.js"), bin, e.url, prof)
	if shots := os.Getenv("INFOBAR_SHOTS"); shots != "" {
		cmd.Env = append(os.Environ(), "INFOBAR_SHOTS="+shots)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
