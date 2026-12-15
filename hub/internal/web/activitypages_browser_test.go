package web_test

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// A chat that ran over a thousand subagents and commands locked the Activity
// panel: every finished one was listed on every poll and drawn at once. The
// panel now draws the running ones and one page of the finished ones (the
// newest), each titled with its goal, and asks for the next page only when the
// user presses "Show N more done". testdata/activitypages/run.js drives the
// real page (Chrome on a phone, and Firefox) over 1,500 finished subagents and
// 200 finished commands: how long the panel takes to show, that scrolling and
// loading a page never stall the page, that nothing is asked before the press,
// and that a reload starts from the first page again.
const (
	pagedSubagents = 1500
	pagedCommands  = 200
)

func TestActivityPagesTheFinishedChrome(t *testing.T) {
	t.Parallel()
	activityPages(t, browserPath(t, "Chrome", true))
}

func TestActivityPagesTheFinishedFirefox(t *testing.T) {
	t.Parallel()
	activityPages(t, browserPath(t, "Firefox", true))
}

func activityPages(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	const t0 = 1764540000.0
	finished := make([]gateway.FinishedSubagent, 0, pagedSubagents)
	for i := range pagedSubagents {
		finished = append(finished, gateway.FinishedSubagent{SubagentID: fmt.Sprintf("sa-%04d", i), Goal: fmt.Sprintf("Lane %d", i),
			Model: todoPtr("qwen"), Status: todoDone, StartedAt: todoPtr(t0 + float64(i)), EndedAt: todoPtr(t0 + float64(i) + 20), ToolCount: todoPtr(3)})
	}
	procs := make([]gateway.ProcessRow, 0, 1+pagedCommands)
	procs = append(procs, gateway.ProcessRow{SessionID: "proc_run", Command: "sleep 600", Status: statusRunning, StartedEpoch: todoPtr(t0 + 50), OutputTail: "tick\n"})
	for i := range pagedCommands {
		procs = append(procs, gateway.ProcessRow{SessionID: fmt.Sprintf("proc_%04d", i), Command: fmt.Sprintf("make %d", i), Status: "exited",
			ExitCode: todoPtr(0), StartedEpoch: todoPtr(t0 - 100000 + float64(i)), ExitedAt: todoPtr(t0 - 99990 + float64(i)), OutputTail: "ok\n"})
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "s1", Title: titleBuild, Live: true, StartedAt: 900,
		Messages: []map[string]any{{kRole: roleUser, kText: "Run the work."}, {kRole: roleAssistant, kText: "Began the work."}},
		Subagents: []gateway.SubagentRow{{SubagentID: "sa-run", Goal: "Still running lane", Status: todoPtr(statusRunning),
			AcceptingSteer: todoPtr(true), StartedAt: todoPtr(t0 + 100), Model: todoPtr("qwen-run")}},
		Finished: finished, Processes: procs})
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "activitypages", "run.js"), bin, e.url, t.TempDir(),
		fmt.Sprint(pagedSubagents), fmt.Sprint(pagedCommands))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Logf("%s", out)
}
