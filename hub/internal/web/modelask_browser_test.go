package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// A model pick that needs a confirmation shows "Model switch needs your
// OK" with its question; approving it ends both for good: after a reload
// and after leaving the chat and coming back they do not return.
// testdata/modelask/run.js drives the real page.
func TestModelAskEndsWhenApprovedChrome(t *testing.T) {
	t.Parallel()
	modelAsk(t, chromePath(t))
}

func TestModelAskEndsWhenApprovedFirefox(t *testing.T) {
	t.Parallel()
	modelAsk(t, firefoxPath(t))
}

func modelAsk(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	e.gw.RequireConfirm("big")
	msgs := []map[string]any{{kRole: roleUser, kText: "Hello."}, {kRole: roleAssistant, kText: "Hi."}}
	e.gw.AddSession(&gatewaytest.Session{ID: "s1", Title: "First chat", Live: true, StartedAt: 900, Messages: msgs})
	e.gw.AddSession(&gatewaytest.Session{ID: "s2", Title: "Second chat", Live: true, StartedAt: 800, Messages: msgs})
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "modelask", "run.js"), bin, e.url, t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
