package web_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// A subagent's step carries a long result cut; opening its card in the
// panel loads the whole result, as a chat's own cut card does.
func TestSubagentCutOutputLoadsChrome(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	chrome := chromePath(t)
	e := setup(t)
	e.gw.SetCapabilities(gateway.CapTranscriptToolDetails)
	const tail = "A LINE ONLY THE WHOLE RESULT HAS"
	whole := `{"output": "` + strings.Repeat("line of the log ", 800) + tail + `", "exit_code": 0}`
	started := float64(time.Now().Add(-time.Minute).Unix())
	e.gw.AddSession(&gatewaytest.Session{ID: "s1", Title: "Cut steps", Live: true, StartedAt: 900,
		Messages: []map[string]any{{kRole: roleUser, kText: "Read the log."}, {kRole: roleAssistant, kText: "A subagent reads it."}},
		Subagents: []gateway.SubagentRow{{SubagentID: "sa-cut", Goal: "read-log", Status: todoPtr(statusRunning),
			AcceptingSteer: todoPtr(true), StartedAt: todoPtr(started)}}})
	e.gw.AddChildRows("s1", "sa-cut",
		map[string]any{kRole: roleUser, kText: "Read the log.", kTimestamp: started},
		map[string]any{kRole: roleAssistant, kText: "", kTimestamp: started + 1,
			kCalls: []map[string]any{{"id": "cut1", fieldName: toolTerminal, kArgs: map[string]any{kCommand: "cat log"}}}},
		map[string]any{kRole: stepTool, fieldName: toolTerminal, kCallID: "cut1", kTimestamp: started + 2, sjResult: whole, keyResultSize: len(whole)},
		map[string]any{kRole: roleAssistant, kText: "Read it.", kTimestamp: started + 3},
	)
	out, err := browserCmd(t.Context(), t, node, filepath.Join("testdata", "subtoolout", "run.js"), chrome, e.url, t.TempDir(), tail).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
