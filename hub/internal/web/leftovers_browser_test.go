package web_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// leftovers.js decides what the end-of-task card asks about and how "by:"
// reads; testdata/leftovers/run.js checks it and the card's apply.
func TestLeftoversScript(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out, err := exec.CommandContext(t.Context(), node, filepath.Join("testdata", "leftovers", "run.js"), filepath.Join("static", "leftovers.js"),
		filepath.Join("testdata", "fakedom.js")).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// The end-of-task card in the chat and in a subagent's steps, the
// Leftovers page and its empty state, in the real page in Chrome:
// testdata/leftoversui/run.js applies the card, deletes from the page
// after its confirm, and checks no ID shows. LEFTOVERS_SHOTS, when set to a
// folder, makes it save each at 412 px and 1280 px, light and dark.
func TestLeftoversChrome(t *testing.T) {
	t.Parallel()
	bin := chromePath(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e, plugin := setupLeftovers(t)
	now := time.Now()
	started := float64(now.Add(-3 * time.Hour).Unix())
	e.gw.AddSession(&gatewaytest.Session{ID: "s1", Title: titleBuild, Live: true, StartedAt: 900,
		Messages: []map[string]any{
			{kRole: roleUser, kText: "Rebase the patch series and run the tests."},
			{kRole: roleAssistant, kText: "Done: the patch series is rebased and the tests pass. A subagent built the file tracking."},
		},
		Subagents: []gateway.SubagentRow{{SubagentID: "sa-0-32c7822c", Goal: "Build file tracking and the end-of-task card for agent leftovers",
			Status: todoPtr("completed"), StartedAt: todoPtr(started)}}})
	e.gw.AddChildRows("s1", "sa-0-32c7822c",
		map[string]any{kRole: roleUser, kText: "Build file tracking.", kTimestamp: started},
		map[string]any{kRole: roleAssistant, kText: "Built it in a worktree, which I keep for the patch series.", kTimestamp: started + 30},
	)
	e.gw.AddSession(&gatewaytest.Session{ID: "s2", Title: "dmrgo", Live: true, StartedAt: 800})
	plugin.SetLeftovers(leftoverFixture(now))
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "leftoversui", "run.js"), bin, e.url, t.TempDir())
	if shots := os.Getenv("LEFTOVERS_SHOTS"); shots != "" {
		cmd.Env = append(os.Environ(), "LEFTOVERS_SHOTS="+shots)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if left := plugin.Leftovers(); len(left) != 0 {
		t.Fatalf("left after the run = %+v", left)
	}
}
