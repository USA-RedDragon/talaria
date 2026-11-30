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

// A message another agent sent a subagent shows in the subagent's panel as
// the agent-message card, never as the user's blue bubble.
// testdata/subagentagentmsg/run.js drives the real page: Chrome on a
// Pixel-sized phone, and Firefox. AGENTMSG_SUB_SHOTS, when set to a folder,
// makes the Chrome run save screenshots there.
func TestSubagentAgentMessageChrome(t *testing.T) {
	t.Parallel()
	subagentAgentMessage(t, chromePath(t))
}

func TestSubagentAgentMessageFirefox(t *testing.T) {
	t.Parallel()
	subagentAgentMessage(t, firefoxPath(t))
}

func subagentAgentMessage(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	head := joinedHead
	steered := head + "Your parent agent wrote everything below this line, not the user. " + joinedPre[len("Another AI agent of this user wrote everything below this line. The user did not write it. "):] +
		"Check the status bar before you go on. Fixture text, not a real chat."
	peer := head + joinedPre + "The build is green. Fixture text, not a real chat."
	started := float64(time.Now().Add(-5 * time.Minute).Unix())
	e.gw.AddSession(&gatewaytest.Session{ID: "s1", Title: "Build", Live: true, StartedAt: 900,
		Messages: []map[string]any{{kRole: roleUser, kText: "Run the build."}, {kRole: roleAssistant, kText: "Started it."}},
		Subagents: []gateway.SubagentRow{{SubagentID: "sa-new", Goal: "check-logs", Status: todoPtr(statusRunning),
			AcceptingSteer: todoPtr(true), StartedAt: todoPtr(started)}}})
	e.gw.AddChildRows("s1", "sa-new",
		map[string]any{kRole: roleUser, kText: "Check the logs.", kTimestamp: started},
		map[string]any{kRole: roleAssistant, kText: "Looking at them.", kTimestamp: started + 5},
		map[string]any{kRole: roleUser, kText: steered, "display_kind": stepSteer, kTimestamp: started + 10},
		map[string]any{kRole: roleUser, kText: peer, "display_kind": stepSteer, kTimestamp: started + 20},
		map[string]any{kRole: roleAssistant, kText: "Noted, going on.", kTimestamp: started + 30},
	)
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "subagentagentmsg", "run.js"), bin, e.url, t.TempDir())
	if shots := os.Getenv("AGENTMSG_SUB_SHOTS"); shots != "" {
		cmd.Env = append(os.Environ(), "AGENTMSG_SUB_SHOTS="+shots)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
