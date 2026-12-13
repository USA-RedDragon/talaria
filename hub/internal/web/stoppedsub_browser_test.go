package web_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// A subagent its parent or the user stopped (or a restart did) is a neutral
// "Stopped" card, not "Failed" with a red icon, and the interrupt notice is not its
// result. Hermes puts the outcome on the row (display_metadata.outcomes); a row
// stored before that has only text and keeps its old card. A real failure stays red.
// testdata/stoppedsub/run.js drives the real page in headless Chrome;
// STOPPED_SHOTS, when set to a folder, makes it save screenshots there.
func TestStoppedSubagentCard(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bin := chromePath(t)
	e := setup(t)
	const notice = "Operation interrupted: waiting for model response (0.9s elapsed)."
	text := func(id, goal, status, result string) string {
		return fmt.Sprintf("[ASYNC DELEGATION COMPLETE — %s]\nA background subagent you dispatched earlier has finished.\n\n"+
			"Original goal: %s\nRole: leaf   Model: claude-opus-5-5\nStatus: %s   API calls: 6   Duration: 17.0s\n--- RESULT ---\n%s", id, goal, status, result)
	}
	interrupted := "Ran on the default subagent route: claude-opus-5-5 via claude-pool.\nPartial output:\n" + notice
	row := func(id, goal, status, result string, outcomes []map[string]any) map[string]any {
		meta := gatewaytest.Authored("hermes", "subagent_result")
		meta["delegation_id"] = id
		if outcomes != nil {
			meta["outcomes"] = outcomes
		}
		return map[string]any{kRole: roleUser, kText: text(id, goal, status, result), keyDisplayKind: "async_delegation_complete", keyDisplayMeta: meta}
	}
	one := func(cause string, partial string) []map[string]any {
		o := map[string]any{keyTaskIndex: 0, keyStatus: statusInterrupted, statusInterrupted: true, "stop_cause": cause}
		if partial != "" {
			o["partial"] = partial
		}
		return []map[string]any{o}
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "stopsub", Title: "Stopped subagent", Live: true, StartedAt: 900, Messages: []map[string]any{
		{kRole: roleUser, kText: "go", keyDisplayMeta: gatewaytest.Authored("user", "")},
		row("d-stop", "Remove the dead picker setting", statusInterrupted, interrupted, one("requested", "")),
		row("d-part", "Read the config", statusInterrupted, "Partial output:\nRead it; nothing changed yet.", one("requested", "Read it; nothing changed yet.")),
		row("d-restart", "Roll the cluster", statusInterrupted, interrupted, one("gateway_shutdown", "")),
		row("d-legacy", "Old row with only text", statusInterrupted, interrupted, nil),
		row("d-fail", "Build the thing", "failed", "The subagent did not complete successfully (status=failed).\nboom", []map[string]any{{keyTaskIndex: 0, keyStatus: "failed"}}),
		row("d-stall", "Stuck one", statusInterrupted, interrupted, []map[string]any{{keyTaskIndex: 0, keyStatus: statusInterrupted, statusInterrupted: true, "stop_cause": "stalled"}}),
		{kRole: roleAssistant, kText: qDone},
	}})
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "stoppedsub", "run.js"), bin, e.url, t.TempDir())
	if shots := os.Getenv("STOPPED_SHOTS"); shots != "" {
		cmd.Env = append(os.Environ(), "STOPPED_SHOTS="+shots)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
