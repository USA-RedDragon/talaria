package service_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
)

const (
	sOther        = "s-other"
	subMine       = "sa-0-mine"
	goalReadStore = "Read the store"
	noteTouch     = "libnx touch test"
	subOther      = "sa-0-other"
	procMine      = "proc_mine"
	procElse      = "proc_else"
	// statusRunning is a running subagent's or process's status.
	statusRunning = "running"
	// statusWaiting is the status of a subagent that ended its turn waiting on a background job.
	statusWaiting = "waiting"
	// statusDone is a finished subagent's status.
	statusDone = "completed"
)

func ptr[T any](v T) *T { return &v }

// activitySetup gives sLive subagents and a process, and another session
// of the same backend its own.
func activitySetup(t *testing.T) *env {
	t.Helper()
	e := setup(t, service.Options{})
	e.gw.AddSession(&gatewaytest.Session{ID: sOther, Live: true,
		Subagents: []gateway.SubagentRow{{SubagentID: subOther, Goal: "other", Status: ptr(statusRunning), AcceptingSteer: ptr(true)}},
		Processes: []gateway.ProcessRow{{SessionID: procElse, Command: "sleep 99", Status: statusRunning}}})
	e.gw.AddSession(&gatewaytest.Session{ID: sLive, Title: liveTitle, Live: true, StartedAt: 2000,
		Subagents: []gateway.SubagentRow{
			{SubagentID: subMine, Goal: goalReadStore, Model: ptr("qwen"), Status: ptr(statusRunning), ToolCount: ptr(3),
				LastTool: ptr(toolTerm), LastPreview: ptr("go test ./..."),
				AcceptingSteer: ptr(true), StartedAt: ptr(1700000000.5)},
			{SubagentID: "sa-1-child", ParentID: ptr(subMine), Depth: ptr(1), Goal: "Child", Status: ptr(statusRunning),
				AcceptingSteer: ptr(false)},
		},
		Processes: []gateway.ProcessRow{{SessionID: procMine, Command: "go test ./...", Status: statusRunning, OutputTail: "ok a\n"}}})
	return e
}

func TestActivityListsOnlyTheSessionsWork(t *testing.T) {
	t.Parallel()
	e := activitySetup(t)
	e.gw.SetPaused(true)
	st, err := e.svc.Activity(context.Background(), userAlice, backendPC, sLive)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Subagents) != 2 || st.Subagents[0].ID != subMine || st.Subagents[0].ToolCount != 3 || st.Subagents[0].Model != "qwen" ||
		st.Subagents[0].LastTool != toolTerm || st.Subagents[0].LastPreview != "go test ./..." ||
		!st.Subagents[0].AcceptingSteer || st.Subagents[1].ParentID != subMine || st.Subagents[1].AcceptingSteer {
		t.Fatalf("subagents = %+v", st.Subagents)
	}
	if len(st.Processes) != 1 || st.Processes[0].ID != procMine || !st.Processes[0].Running || st.Processes[0].Output != "ok a\n" {
		t.Fatalf("processes = %+v", st.Processes)
	}
	if !st.Paused {
		t.Fatal("paused not passed on")
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	if _, ok := m["active"]; ok || strings.Contains(string(raw), subOther) {
		t.Fatalf("another chat's subagents leaked: %s", raw)
	}
	for _, c := range e.gw.Calls() {
		if c.Method == gateway.MethodSubagentList || c.Method == gateway.MethodProcessList {
			if c.Params["session_id"] != sLive || len(c.Params) != 1 {
				t.Fatalf("%s params = %v", c.Method, c.Params)
			}
		}
	}
}

// A subagent that ended its turn waiting on a background job (Hermes patch
// 0092) is listed as "waiting" with the job's command, and the hub passes
// both on as they are.
func TestActivityPassesOnAWaitingSubagent(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	e.gw.AddSession(&gatewaytest.Session{ID: sLive, Live: true,
		Subagents: []gateway.SubagentRow{{SubagentID: subMine, Goal: "Build", Status: ptr(statusWaiting),
			WaitingOn: []string{"make -j8 all"}, AcceptingSteer: ptr(false), StartedAt: ptr(1700000000.5)}}})
	st, err := e.svc.Activity(context.Background(), userAlice, backendPC, sLive)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Subagents) != 1 || st.Subagents[0].Status != statusWaiting || len(st.Subagents[0].WaitingOn) != 1 || st.Subagents[0].WaitingOn[0] != "make -j8 all" {
		t.Fatalf("subagents = %+v", st.Subagents)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"waiting_on":["make -j8 all"]`) {
		t.Fatalf("waiting_on not in the answer: %s", raw)
	}
}

// A message to a subagent waiting on its job wakes it (Hermes answers "delivered", not "queued"); the hub takes both.
func TestSteerReachesAWaitingSubagent(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	e.gw.AddSession(&gatewaytest.Session{ID: sLive, Live: true,
		Subagents: []gateway.SubagentRow{{SubagentID: subMine, Goal: "Build", Status: ptr(statusWaiting),
			WaitingOn: []string{"make test"}, AcceptingSteer: ptr(true), StartedAt: ptr(1700000000.5)}}})
	if err := e.svc.SteerSubagent(context.Background(), userAlice, backendPC, sLive, subMine, " hello? "); err != nil {
		t.Fatalf("steer = %v", err)
	}
	if got := e.gw.Steers(); len(got) != 1 || got[0].Text != "hello?" {
		t.Fatalf("steers = %+v", got)
	}
}

func TestActivityRefusesOtherUsers(t *testing.T) {
	t.Parallel()
	e := activitySetup(t)
	ctx := context.Background()
	if _, err := e.svc.Activity(ctx, userBob, backendPC, sLive); !errors.Is(err, hub.ErrForbidden) {
		t.Fatalf("activity = %v", err)
	}
	if err := e.svc.SteerSubagent(ctx, userBob, backendPC, sLive, subMine, "hi"); !errors.Is(err, hub.ErrForbidden) {
		t.Fatalf("steer = %v", err)
	}
	if err := e.svc.StopProcess(ctx, userBob, backendPC, sLive, procMine); !errors.Is(err, hub.ErrForbidden) {
		t.Fatalf("kill = %v", err)
	}
	if _, err := e.svc.Background(ctx, userBob, backendPC, sLive, "x"); !errors.Is(err, hub.ErrForbidden) {
		t.Fatalf("background = %v", err)
	}
	if _, err := e.svc.PauseSubagents(ctx, userBob, backendPC, sLive, true); !errors.Is(err, hub.ErrForbidden) {
		t.Fatalf("pause = %v", err)
	}
}

func TestSteerAndStopActOnlyOnTheSessionsSubagents(t *testing.T) {
	t.Parallel()
	e := activitySetup(t)
	ctx := context.Background()
	if err := e.svc.SteerSubagent(ctx, userAlice, backendPC, sLive, subMine, "  also add a test  "); err != nil {
		t.Fatal(err)
	}
	if got := e.gw.Steers(); len(got) != 1 || got[0] != (gatewaytest.Steer{SessionID: sLive, SubagentID: subMine, Text: "also add a test"}) {
		t.Fatalf("steers = %+v", got)
	}
	if err := e.svc.SteerSubagent(ctx, userAlice, backendPC, sLive, subOther, "hi"); !errors.Is(err, hub.ErrUnknownSubagent) {
		t.Fatalf("steer of another chat's subagent = %v", err)
	}
	if err := e.svc.SteerSubagent(ctx, userAlice, backendPC, sLive, "sa-1-child", "hi"); !errors.Is(err, hub.ErrSteerRejected) {
		t.Fatalf("steer of a subagent that takes none = %v", err)
	}
	if err := e.svc.SteerSubagent(ctx, userAlice, backendPC, sLive, subMine, "   "); !errors.Is(err, hub.ErrBadValue) {
		t.Fatalf("empty steer = %v", err)
	}
	if len(e.gw.Steers()) != 1 {
		t.Fatalf("steers = %+v", e.gw.Steers())
	}
	if err := e.svc.StopSubagent(ctx, userAlice, backendPC, sLive, subOther); !errors.Is(err, hub.ErrUnknownSubagent) {
		t.Fatalf("stop of another chat's subagent = %v", err)
	}
	if s, _ := e.gw.Session(sOther); len(s.Subagents) != 1 {
		t.Fatal("another chat's subagent was stopped")
	}
	if err := e.svc.StopSubagent(ctx, userAlice, backendPC, sLive, subMine); err != nil {
		t.Fatal(err)
	}
	tail, err := e.svc.SubagentTail(ctx, userAlice, backendPC, sLive, "sa-1-child")
	if err != nil || !tail.Available || tail.Text == "" {
		t.Fatalf("tail = %+v, %v", tail, err)
	}
	if _, err := e.svc.SubagentTail(ctx, userAlice, backendPC, sLive, subOther); !errors.Is(err, hub.ErrUnknownSubagent) {
		t.Fatalf("tail of another chat's subagent = %v", err)
	}
}

func TestStopProcessKillsOnlyTheSessionsOwn(t *testing.T) {
	t.Parallel()
	e := activitySetup(t)
	ctx := context.Background()
	if err := e.svc.StopProcess(ctx, userAlice, backendPC, sLive, procElse); !errors.Is(err, hub.ErrUnknownProcess) {
		t.Fatalf("kill of another chat's process = %v", err)
	}
	for _, c := range e.gw.Calls() {
		if c.Method == gateway.MethodProcessKill {
			t.Fatalf("process.kill sent for another chat's process: %v", c.Params)
		}
	}
	if err := e.svc.StopProcess(ctx, userAlice, backendPC, sLive, procMine); err != nil {
		t.Fatal(err)
	}
	s, _ := e.gw.Session(sLive)
	if s.Processes[0].Status != "exited" {
		t.Fatalf("process = %+v", s.Processes[0])
	}
	if o, _ := e.gw.Session(sOther); o.Processes[0].Status != "running" {
		t.Fatal("another chat's process was killed")
	}
}

func TestPauseSubagentsNamesTheSession(t *testing.T) {
	t.Parallel()
	e := activitySetup(t)
	paused, err := e.svc.PauseSubagents(context.Background(), userAlice, backendPC, sLive, true)
	if err != nil || !paused {
		t.Fatalf("pause = %v, %v", paused, err)
	}
	for _, c := range e.gw.Calls() {
		if c.Method == gateway.MethodDelegationPause && (c.Params["session_id"] != sLive || c.Params["paused"] != true) {
			t.Fatalf("delegation.pause params = %v", c.Params)
		}
	}
}

func TestBackgroundPromptReachesViewers(t *testing.T) {
	t.Parallel()
	e := activitySetup(t)
	ctx := context.Background()
	ch, stop, err := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	next(t, ch)
	if _, err := e.svc.Background(ctx, userAlice, backendPC, sLive, " "); !errors.Is(err, hub.ErrBadValue) {
		t.Fatalf("empty prompt = %v", err)
	}
	id, err := e.svc.Background(ctx, userAlice, backendPC, sLive, "summarize the PRs")
	if err != nil || len(id) < 4 || id[:3] != "bg_" {
		t.Fatalf("background = %q, %v", id, err)
	}
	// The answer may come before the hub's background.start: the fake
	// answers at once.
	var start, done map[string]any
	for start == nil || done == nil {
		ev := next(t, ch)
		switch ev.Kind {
		case service.BackgroundStartEvent:
			_ = json.Unmarshal(ev.Data, &start)
		case gateway.BackgroundCompleteEvent:
			_ = json.Unmarshal(ev.Data, &done)
		}
	}
	if start["task_id"] != id || start["text"] != "summarize the PRs" || done["task_id"] != id {
		t.Fatalf("start = %v, done = %v", start, done)
	}
}

func TestSessionsCountActivity(t *testing.T) {
	t.Parallel()
	e := activitySetup(t)
	ss, err := e.svc.Sessions(context.Background(), userAlice)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	for _, s := range ss {
		got[s.ID] = s.Activity
	}
	if got[sLive] != 3 || got[sOther] != 2 || got["s-old"] != 0 {
		t.Fatalf("activity = %v", got)
	}
}

func TestSessionExists(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	ctx := context.Background()
	if ok, err := e.svc.SessionExists(ctx, userAlice, backendPC, "s-old"); !ok || err != nil {
		t.Fatalf("stored session = %v, %v", ok, err)
	}
	if ok, err := e.svc.SessionExists(ctx, userAlice, backendPC, "s-deleted"); ok || err != nil {
		t.Fatalf("deleted session = %v, %v", ok, err)
	}
	if _, err := e.svc.SessionExists(ctx, userBob, backendPC, "s-old"); !errors.Is(err, hub.ErrForbidden) {
		t.Fatalf("bob = %v", err)
	}
	for _, c := range e.gw.Calls() {
		if c.Method == gateway.MethodSessionResume {
			t.Fatal("SessionExists subscribed to a session")
		}
	}
}

func TestBackgroundToolOnlyWhereHermesCan(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	e.gw.AddSession(&gatewaytest.Session{ID: sLive, Title: liveTitle, Live: true, StartedAt: 2000, Running: true, Generation: 4})
	ctx := context.Background()
	if err := e.svc.BackgroundTool(ctx, userAlice, backendPC, sLive, "call_1"); !errors.Is(err, hub.ErrNoToolBackground) {
		t.Fatalf("background tool on an old Hermes = %v", err)
	}
	for _, c := range e.gw.Calls() {
		if c.Method == gateway.MethodBackgroundTool {
			t.Fatalf("%s sent to a Hermes that does not list %s", c.Method, gateway.CapToolBackground)
		}
	}
	if err := e.svc.BackgroundTool(ctx, userBob, backendPC, sLive, "call_1"); !errors.Is(err, hub.ErrForbidden) {
		t.Fatalf("another user = %v", err)
	}
}

func TestBackgroundToolAsksTheRunningTurn(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	e.gw.SetCapabilities(gateway.CapToolBackground)
	e.gw.AddSession(&gatewaytest.Session{ID: sLive, Title: liveTitle, Live: true, StartedAt: 2000, Running: true, Generation: 4})
	e.gw.AddSession(&gatewaytest.Session{ID: sOther, Live: true, StartedAt: 1000})
	ctx := context.Background()
	if err := e.svc.BackgroundTool(ctx, userAlice, backendPC, sLive, "call_1"); err != nil {
		t.Fatal(err)
	}
	var sent []map[string]any
	for _, c := range e.gw.Calls() {
		if c.Method == gateway.MethodBackgroundTool {
			sent = append(sent, c.Params)
		}
	}
	if len(sent) != 1 || sent[0]["session_id"] != sLive || sent[0]["tool_call_id"] != "call_1" || sent[0]["execution_generation"] != float64(4) {
		t.Fatalf("sent = %v", sent)
	}
	if err := e.svc.BackgroundTool(ctx, userAlice, backendPC, sOther, ""); !errors.Is(err, hub.ErrNoRunningTool) {
		t.Fatalf("idle session = %v", err)
	}
}

func TestSnapshotSaysWhetherToolsCanMove(t *testing.T) {
	t.Parallel()
	for _, capable := range []bool{false, true} {
		e := setup(t, service.Options{})
		if capable {
			e.gw.SetCapabilities(gateway.CapToolBackground)
		}
		e.gw.AddSession(&gatewaytest.Session{ID: sLive, Title: liveTitle, Live: true, StartedAt: 2000})
		ch, stop, err := e.svc.Attach(context.Background(), userAlice, backendPC, sLive, 0)
		if err != nil {
			t.Fatal(err)
		}
		var snap hub.Snapshot
		if err := json.Unmarshal(next(t, ch).Data, &snap); err != nil {
			t.Fatal(err)
		}
		stop()
		if snap.ToolBackground != capable {
			t.Fatalf("capable %v: snapshot tool_background = %v", capable, snap.ToolBackground)
		}
	}
}

func TestActivityWaitsOutARestartWaitRefusal(t *testing.T) {
	t.Parallel()
	e := activitySetup(t)
	e.gw.RefuseWhileDraining(gateway.MethodSubagentList, 2)
	e.gw.RefuseWhileDraining(gateway.MethodProcessList, 1)
	st, err := e.svc.Activity(context.Background(), userAlice, backendPC, sLive)
	if err != nil {
		t.Fatalf("activity during a restart wait: %v", err)
	}
	if len(st.Subagents) != 2 || len(st.Processes) != 1 {
		t.Fatalf("activity = %+v", st)
	}
}

func TestActivityWaitsOutARestartClose(t *testing.T) {
	t.Parallel()
	e := activitySetup(t)
	if _, err := e.svc.Activity(context.Background(), userAlice, backendPC, sLive); err != nil {
		t.Fatal(err)
	}
	e.gw.RestartConnections()
	st, err := e.svc.Activity(context.Background(), userAlice, backendPC, sLive)
	if err != nil {
		t.Fatalf("activity after a restart close: %v", err)
	}
	if len(st.Subagents) != 2 {
		t.Fatalf("subagents = %+v", st.Subagents)
	}
}

func TestActivityStillFailsOnARealRefusal(t *testing.T) {
	t.Parallel()
	e := activitySetup(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := e.svc.Activity(ctx, userAlice, backendPC, "s-missing"); err == nil {
		t.Fatal("an unknown session must still fail")
	}
}

// A restart hands a running subagent to a new Hermes process, which lists a
// later start and a fresh tool count. The hub keeps the earliest start and the
// highest count, also after the hub itself restarted.
func TestActivityKeepsStartAndToolsAcrossARestart(t *testing.T) {
	t.Parallel()
	st, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e := setup(t, service.Options{SubagentLog: st})
	list := func(svc *service.Service, started float64, tools int) hub.Subagent {
		t.Helper()
		e.gw.AddSession(&gatewaytest.Session{ID: sLive, Title: liveTitle, Live: true, StartedAt: 2000,
			Subagents: []gateway.SubagentRow{{SubagentID: subMine, Goal: "g", Status: ptr(statusRunning), ToolCount: ptr(tools),
				AcceptingSteer: ptr(true), StartedAt: ptr(started)}}})
		got, err := svc.Activity(t.Context(), userAlice, backendPC, sLive)
		if err != nil || len(got.Subagents) != 1 {
			t.Fatalf("activity = %+v %v", got, err)
		}
		return got.Subagents[0]
	}
	realStart := 1_800_000_000.0
	if s := list(e.svc, realStart, 41); s.StartedAt != realStart || s.ToolCount != 41 {
		t.Fatalf("before = %v %d", s.StartedAt, s.ToolCount)
	}
	// Hermes restarted: start now, 0 tools.
	if s := list(e.svc, realStart+1000, 0); s.StartedAt != realStart || s.ToolCount != 41 {
		t.Fatalf("after the Hermes restart = %v %d", s.StartedAt, s.ToolCount)
	}
	// The hub restarted too: a new service over the same store.
	e2 := setup(t, service.Options{SubagentLog: st})
	e.gw, e.svc = e2.gw, e2.svc
	if s := list(e2.svc, realStart+2000, 2); s.StartedAt != realStart || s.ToolCount != 41 {
		t.Fatalf("after the hub restart = %v %d", s.StartedAt, s.ToolCount)
	}
	if s := list(e2.svc, realStart+2000, 50); s.ToolCount != 50 {
		t.Fatalf("a higher count = %d", s.ToolCount)
	}
}

// The subagents that ended are listed by the owner from stored data, so a
// reload or a return to the chat shows them with how they ended, and the
// hub passes on only the session's own.
func TestActivityListsFinishedSubagentsFromStoredData(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	e.gw.AddSession(&gatewaytest.Session{ID: sOther, Live: true,
		Finished: []gateway.FinishedSubagent{{SubagentID: subOther, Goal: "other chat", Status: statusDone}}})
	e.gw.AddSession(&gatewaytest.Session{ID: sLive, Live: true,
		Subagents: []gateway.SubagentRow{{SubagentID: subMine, Goal: "Still running", Status: ptr(statusRunning), AcceptingSteer: ptr(true), StartedAt: ptr(1700000000.5)}},
		Finished: []gateway.FinishedSubagent{
			{SubagentID: "sa-0-done", Goal: "Finished work", Model: ptr("qwen"), Status: statusDone, StartedAt: ptr(1700000001.0), EndedAt: ptr(1700000009.0),
				ToolCount: ptr(4), ChildSessionID: ptr("child-1")},
			{SubagentID: "sa-0-cut", ParentID: ptr(subMine), Goal: "Stopped work", Status: "interrupted", StopCause: ptr("requested"),
				StartedAt: ptr(1700000002.0), EndedAt: ptr(1700000004.0)},
		}})
	st, err := e.svc.Activity(context.Background(), userAlice, backendPC, sLive)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]hub.Subagent{}
	for _, s := range st.Subagents {
		got[s.ID] = s
	}
	done, cut := got["sa-0-done"], got["sa-0-cut"]
	if len(st.Subagents) != 3 || got[subMine].Status != statusRunning || done.Status != statusDone || done.Goal != "Finished work" ||
		done.Model != "qwen" || done.EndedAt != 1700000009.0 || done.StartedAt != 1700000001.0 || done.ToolCount != 4 || done.ChildSessionID != "child-1" ||
		cut.Status != "interrupted" || cut.StopCause != "requested" || cut.ParentID != subMine || cut.AcceptingSteer || done.AcceptingSteer {
		t.Fatalf("subagents = %+v", st.Subagents)
	}
	if _, leaked := got[subOther]; leaked {
		t.Fatalf("another chat's finished subagent leaked: %+v", st.Subagents)
	}
}

// A chat with over a thousand finished subagents and commands: opening the
// panel asks Hermes for the running ones and the first page of the finished
// ones, with no page params at all (an older Hermes refuses them); the next
// page is read only when asked, by the cursor Hermes gave, and the pages tile
// the list with no row repeated or skipped. A cursor that is not the chat's is
// a bad value, not a server error.
func TestActivityPagesTheFinishedOnes(t *testing.T) {
	t.Parallel()
	const n = 1500
	e := setup(t, service.Options{})
	finished := make([]gateway.FinishedSubagent, 0, n)
	procs := make([]gateway.ProcessRow, 0, n+1)
	for i := range n {
		at := 1700000000.0 + float64(i)
		finished = append(finished, gateway.FinishedSubagent{SubagentID: fmt.Sprintf("sa-%04d", i), Goal: fmt.Sprintf("Lane %d", i), Status: statusDone,
			StartedAt: ptr(at - 5), EndedAt: ptr(at)})
		procs = append(procs, gateway.ProcessRow{SessionID: fmt.Sprintf("proc_%04d", i), Command: fmt.Sprintf("make %d", i), Status: "exited",
			ExitCode: ptr(0), ExitedAt: ptr(at)})
	}
	procs = append(procs, gateway.ProcessRow{SessionID: "proc_run", Command: "sleep 600", Status: statusRunning})
	e.gw.AddSession(&gatewaytest.Session{ID: sLive, Live: true,
		Subagents: []gateway.SubagentRow{{SubagentID: subMine, Goal: "Still running", Status: ptr(statusRunning), AcceptingSteer: ptr(true), StartedAt: ptr(1700000000.5)}},
		Finished:  finished, Processes: procs})
	st, err := e.svc.Activity(context.Background(), userAlice, backendPC, sLive)
	if err != nil {
		t.Fatal(err)
	}
	if len(st.Subagents) != 51 || st.SubagentsTotal != n || st.SubagentsNext == "" || st.ProcessesTotal != n || st.ProcessesNext == "" || len(st.Processes) != 51 {
		t.Fatalf("first page: %d subagents (total %d), %d commands (total %d)", len(st.Subagents), st.SubagentsTotal, len(st.Processes), st.ProcessesTotal)
	}
	first := st.Subagents[1]
	if first.ID != "sa-1499" || first.Goal != "Lane 1499" {
		t.Fatalf("the newest finished subagent is first, with its goal: %+v", first)
	}
	opened := len(e.gw.Calls())
	for _, c := range e.gw.Calls() {
		if _, ok := c.Params["finished_after"]; ok || len(c.Params) != 1 && (c.Method == gateway.MethodSubagentList || c.Method == gateway.MethodProcessList) {
			t.Fatalf("opening the panel asked for more than the first page: %s %v", c.Method, c.Params)
		}
	}
	pages := readAllPages(t, e, st, n)
	pg, err := e.svc.ActivityMore(context.Background(), userAlice, backendPC, sLive, hub.ActivityProcesses, st.ProcessesNext)
	if err != nil || len(pg.Processes) != 50 || pg.Processes[0].ID != "proc_1449" || pg.Total != n {
		t.Fatalf("second page of commands: %v %d %+v", err, len(pg.Processes), pg.Processes[:1])
	}
	if got := len(e.gw.Calls()); got != opened+pages { // each later page of subagents, then one page of commands
		t.Fatalf("calls after opening = %d, want one per page asked (%d)", got-opened, pages)
	}
	checkBadCursors(t, e)
}

// readAllPages reads every page of the finished subagents after the first and
// checks they tile the list: no row twice, none missing. It returns how many
// pages there were, the first included.
func readAllPages(t *testing.T, e *env, st hub.ActivityState, n int) int {
	t.Helper()
	seen := map[string]int{}
	for _, s := range st.Subagents[1:] {
		seen[s.ID]++
	}
	cur, pages := st.SubagentsNext, 1
	for cur != "" {
		pg, err := e.svc.ActivityMore(context.Background(), userAlice, backendPC, sLive, hub.ActivitySubagents, cur)
		if err != nil {
			t.Fatal(err)
		}
		if pg.Total != n || len(pg.Subagents) > 50 {
			t.Fatalf("page %d: total %d, %d rows", pages, pg.Total, len(pg.Subagents))
		}
		for _, s := range pg.Subagents {
			seen[s.ID]++
		}
		cur, pages = pg.Next, pages+1
	}
	if len(seen) != n || pages != n/50 {
		t.Fatalf("pages tile %d of %d subagents in %d pages", len(seen), n, pages)
	}
	for id, c := range seen {
		if c != 1 {
			t.Fatalf("%s came %d times", id, c)
		}
	}
	return pages
}

// checkBadCursors checks a cursor that is none of the chat's is a bad value.
func checkBadCursors(t *testing.T, e *env) {
	t.Helper()
	for _, bad := range []string{"garbage", base64.RawURLEncoding.EncodeToString([]byte(`["process","other",1,"x"]`))} {
		if _, err := e.svc.ActivityMore(context.Background(), userAlice, backendPC, sLive, hub.ActivitySubagents, bad); !errors.Is(err, hub.ErrBadValue) {
			t.Fatalf("cursor %q = %v, want a bad value", bad, err)
		}
	}
	if _, err := e.svc.ActivityMore(context.Background(), userAlice, backendPC, sLive, hub.ActivitySubagents, ""); !errors.Is(err, hub.ErrBadValue) {
		t.Fatalf("no cursor = %v", err)
	}
}
