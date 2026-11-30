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

const (
	titleBuild = "Build"
	okOutput   = `{"output": "ok", "exit_code": 0}`
)

// UNIFY_SHOTS=dir saves the main chat and a subagent's panel at 412 px and
// on a desktop, light and dark, from the same fixture, so the two can be
// compared by eye. Without it the test does not run.
func TestUnifyShotsChrome(t *testing.T) {
	t.Parallel()
	shots := os.Getenv("UNIFY_SHOTS")
	if shots == "" {
		t.Skip("UNIFY_SHOTS is not set")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bin := chromePath(t)
	e := setup(t)
	started := float64(time.Now().Add(-5 * time.Minute).Unix())
	call := func(id, name, args string) map[string]any {
		return map[string]any{"id": id, fnKey: map[string]any{fieldName: name, ilArgs: args}}
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "s1", Title: titleBuild, Live: true, StartedAt: 900,
		Messages: []map[string]any{
			{kRole: roleUser, kText: "Run the build and check the logs."},
			{kRole: roleAssistant, kText: "", kCalls: []any{call("m1", toolTerminal, `{"command":"make build"}`)}},
			{kRole: stepTool, kCallID: "m1", fieldName: toolTerminal, kText: okOutput},
			{kRole: roleAssistant, kText: "The build passed. A subagent reads the logs."},
		},
		Subagents: []gateway.SubagentRow{{SubagentID: "sa-new", Goal: "check-logs", Status: todoPtr(statusRunning),
			AcceptingSteer: todoPtr(true), StartedAt: todoPtr(started)}}})
	e.gw.AddChildRows("s1", "sa-new",
		map[string]any{kRole: roleUser, kText: "Check the logs.", kTimestamp: started},
		map[string]any{kRole: roleAssistant, kText: "", kCalls: []any{call("c1", toolTerminal, `{"command":"journalctl -n 20"}`)}, kTimestamp: started + 2},
		map[string]any{kRole: stepTool, kCallID: "c1", fieldName: toolTerminal, kText: `{"output": "no errors", "exit_code": 0}`, kTimestamp: started + 4},
		map[string]any{kRole: roleAssistant, kText: "The logs are clean.", kTimestamp: started + 30},
	)
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "unifyshots", "run.js"), bin, e.url, t.TempDir())
	cmd.Env = append(os.Environ(), "UNIFY_SHOTS="+shots)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
