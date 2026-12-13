package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// A chat's subagents and background commands, running and finished, and each
// one's history, are listed from stored data: after a reload and after leaving
// the chat and returning, the running ones and the finished ones are all in the
// Activity panel with their status, and a finished one's history opens.
// testdata/activityreload/run.js drives the real page: Chrome on a phone, and
// Firefox.
// statusEnded is the status of a process that exited.
const statusEnded = "exited"

func TestActivityStaysAfterReloadChrome(t *testing.T) {
	t.Parallel()
	activityStays(t, chromePath(t))
}

func TestActivityStaysAfterReloadFirefox(t *testing.T) {
	t.Parallel()
	activityStays(t, firefoxPath(t))
}

func activityStays(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	const t0 = 1764540000.0
	e.gw.AddSession(&gatewaytest.Session{ID: "s2", Title: "Elsewhere", Live: true, StartedAt: 800,
		Messages:  []map[string]any{{kRole: roleUser, kText: "Another chat."}},
		Finished:  []gateway.FinishedSubagent{{SubagentID: "sa-else", Goal: "Another chat's lane", Status: todoDone, StartedAt: todoPtr(t0), EndedAt: todoPtr(t0 + 5)}},
		Processes: []gateway.ProcessRow{{SessionID: "proc_else", Command: "echo OTHER_CHAT_CMD", Status: statusEnded, ExitCode: todoPtr(0), StartedEpoch: todoPtr(t0), ExitedAt: todoPtr(t0 + 1), OutputTail: "OTHER_CHAT_CMD\n"}}})
	e.gw.AddSession(&gatewaytest.Session{ID: "s1", Title: titleBuild, Live: true, StartedAt: 900,
		Messages: []map[string]any{{kRole: roleUser, kText: "Run the work."}, {kRole: roleAssistant, kText: "Began the work."}},
		Subagents: []gateway.SubagentRow{{SubagentID: "sa-run", Goal: "Still running lane", Status: todoPtr(statusRunning),
			AcceptingSteer: todoPtr(true), StartedAt: todoPtr(t0 + 100), Model: todoPtr("qwen-run")}},
		Finished: []gateway.FinishedSubagent{{SubagentID: "sa-done", Goal: "Finished lane", Model: todoPtr("qwen-done"), Status: todoDone,
			StartedAt: todoPtr(t0), EndedAt: todoPtr(t0 + 20), ToolCount: todoPtr(3), ChildSessionID: todoPtr("child-done")},
			{SubagentID: "sa-cut", Goal: "Cut by a restart", Status: "interrupted", StopCause: todoPtr("gateway_shutdown"), StartedAt: todoPtr(t0), EndedAt: todoPtr(t0 + 8)},
			{SubagentID: "sa-bad", Goal: "Hit a limit", Status: "failed", FailureReason: todoPtr("rate_limit"), StartedAt: todoPtr(t0), EndedAt: todoPtr(t0 + 9)}},
		Processes: []gateway.ProcessRow{
			{SessionID: "proc_run", Command: "sleep 600", Status: statusRunning, StartedEpoch: todoPtr(t0 + 50), OutputTail: "tick\n"},
			{SessionID: "proc_done", Command: "make all", Status: statusEnded, ExitCode: todoPtr(0), StartedEpoch: todoPtr(t0 + 10), ExitedAt: todoPtr(t0 + 40), OutputTail: "BUILD_OK_MARKER\n"},
		}})
	e.gw.AddChildRows("s1", "sa-done",
		map[string]any{kRole: roleUser, kText: "Do the finished lane.", kTimestamp: t0},
		map[string]any{kRole: roleAssistant, kText: "All done here, FINISHED_HISTORY_MARKER.", kTimestamp: t0 + 20},
	)
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "activityreload", "run.js"), bin, e.url, t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
