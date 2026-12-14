package service_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

const sRunning = "s-running"

func runningEnv(t *testing.T, opts service.Options) *env {
	t.Helper()
	e := setup(t, opts)
	e.gw.AddSession(&gatewaytest.Session{ID: sRunning, Title: "Working", Live: true, Running: true, StartedAt: 2500,
		Messages: []map[string]any{{kRole: roleUser, kText: "go"}}})
	return e
}

// commands is the slash commands a snapshot lists as waiting.
func snapshotCommands(t *testing.T, e *env) []hub.Pending {
	t.Helper()
	ch, stop, err := e.svc.Attach(context.Background(), userAlice, backendPC, sRunning, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	var snap hub.Snapshot
	if err := json.Unmarshal(next(t, ch).Data, &snap); err != nil {
		t.Fatal(err)
	}
	var out []hub.Pending
	for _, p := range snap.Pending {
		if p.Command {
			out = append(out, p)
		}
	}
	return out
}

// /compress sent while a turn runs is held by the hub, listed in every
// snapshot (a reload, another device) and run once when the turn ends.
func TestCompressWhileRunningWaitsForTheTurn(t *testing.T) {
	t.Parallel()
	e := runningEnv(t, service.Options{})
	ctx := context.Background()
	ch, stop, err := e.svc.Attach(ctx, userAlice, backendPC, sRunning, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	next(t, ch)
	res, err := e.svc.Prompt(ctx, userAlice, backendPC, sRunning, "/compress keep the API")
	if err != nil || !res.Deferred || res.ID == "" || res.Command {
		t.Fatalf("compress while running = %+v %v", res, err)
	}
	if got := e.gw.Compressions(); len(got) != 0 {
		t.Fatalf("compressed during the turn: %q", got)
	}
	cmds := snapshotCommands(t, e)
	if len(cmds) != 1 || cmds[0].ID != res.ID || cmds[0].SubmissionID != res.ID || cmds[0].Text != "/compress keep the API" ||
		cmds[0].Status != hub.PendingQueued || cmds[0].Running {
		t.Fatalf("a reload sees %+v, want the queued command %s", cmds, res.ID)
	}
	// The same ID again is the same command.
	if again, err := e.svc.Prompt(hub.WithSubmissionID(ctx, res.ID), userAlice, backendPC, sRunning, "/compress keep the API"); err != nil || !again.Deferred || again.ID != res.ID {
		t.Fatalf("again = %+v %v", again, err)
	}
	if n := len(snapshotCommands(t, e)); n != 1 {
		t.Fatalf("%d queued commands after a retry, want 1", n)
	}
	e.gw.FinishReply(sRunning, "done")
	evs := until(t, ch, hub.KindCommandDone)
	var done hub.HeldInput
	if err := json.Unmarshal(evs[len(evs)-1].Data, &done); err != nil || done.ID != res.ID || done.Message == "" {
		t.Fatalf("command.done = %+v %v", done, err)
	}
	if k := kinds(evs); !slices.Contains(k, hub.KindCommandStarted) {
		t.Fatalf("events %v: no command.started", k)
	}
	if got := e.gw.Compressions(); !slices.Equal(got, []string{"keep the API"}) {
		t.Fatalf("compressions = %q, want one", got)
	}
	time.Sleep(150 * time.Millisecond)
	if got := e.gw.Compressions(); len(got) != 1 {
		t.Fatalf("compressions later = %q, want one", got)
	}
	if n := len(snapshotCommands(t, e)); n != 0 {
		t.Fatalf("%d commands listed after it ran", n)
	}
}

// Stop takes a queued command back as it takes a queued message: cancelling
// it removes it, and it never runs.
func TestQueuedCompressCanBeCancelled(t *testing.T) {
	t.Parallel()
	e := runningEnv(t, service.Options{})
	ctx := context.Background()
	ch, stop, err := e.svc.Attach(ctx, userAlice, backendPC, sRunning, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	next(t, ch)
	res, err := e.svc.Prompt(ctx, userAlice, backendPC, sRunning, "/compress")
	if err != nil || !res.Deferred {
		t.Fatalf("compress = %+v %v", res, err)
	}
	if err := e.svc.CancelInput(ctx, userBob, backendPC, sRunning, res.ID); err == nil {
		t.Fatal("bob cancelled alice's command")
	}
	if err := e.svc.CancelInput(ctx, userAlice, backendPC, sRunning, res.ID); err != nil {
		t.Fatalf("cancel = %v", err)
	}
	until(t, ch, hub.KindCommandCancelled)
	if err := e.svc.CancelInput(ctx, userAlice, backendPC, sRunning, res.ID); err == nil {
		t.Fatal("a command cancelled twice")
	}
	e.gw.FinishReply(sRunning, "done")
	time.Sleep(300 * time.Millisecond)
	if got := e.gw.Compressions(); len(got) != 0 {
		t.Fatalf("a cancelled command ran: %q", got)
	}
}

// With a store the queue is shared: a second hub replica lists the command
// and, of two that see the turn end, only one runs it.
func TestQueuedCompressSurvivesAnotherReplica(t *testing.T) {
	t.Parallel()
	q := newQueue(t)
	e := runningEnv(t, service.Options{Commands: q})
	ctx := context.Background()
	res, err := e.svc.Prompt(ctx, userAlice, backendPC, sRunning, "/compress")
	if err != nil || !res.Deferred {
		t.Fatalf("compress = %+v %v", res, err)
	}
	list, err := q.Commands(ctx, backendPC, sRunning)
	if err != nil || len(list) != 1 || list[0].ID != res.ID {
		t.Fatalf("queue = %+v %v", list, err)
	}
	// A second replica over the same queue and gateway.
	svc2 := service.New(e.cfg.Backends, groups{userAlice: {groupAdmins}}, service.Options{Commands: q})
	t.Cleanup(svc2.Close)
	ch, stop, err := svc2.Attach(ctx, userAlice, backendPC, sRunning, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	var snap hub.Snapshot
	if err := json.Unmarshal(next(t, ch).Data, &snap); err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(snap.Pending, func(p hub.Pending) bool { return p.Command && p.ID == res.ID }) {
		t.Fatalf("the other replica's snapshot lacks the command: %+v", snap.Pending)
	}
	e.gw.FinishReply(sRunning, "done")
	waitFor(t, "the compression", func() bool { return len(e.gw.Compressions()) > 0 })
	time.Sleep(300 * time.Millisecond)
	if got := e.gw.Compressions(); len(got) != 1 {
		t.Fatalf("compressions = %q, want exactly one across both replicas", got)
	}
}

// A command queued while the hub was down runs when it is up again and the
// turn has ended, with no page open.
func TestQueuedCompressRunsAfterARestart(t *testing.T) {
	t.Parallel()
	q := newQueue(t)
	e := runningEnv(t, service.Options{Commands: q})
	ctx := context.Background()
	if ok, err := q.AddCommand(ctx, backendPC, sRunning, hub.QueuedCommand{ID: "hub-restart-1", Text: "/compress", At: time.Now()}); err != nil || !ok {
		t.Fatal(ok, err)
	}
	e.gw.SetRunning(sRunning, false)
	svc2 := service.New(e.cfg.Backends, groups{userAlice: {groupAdmins}}, service.Options{Commands: q})
	t.Cleanup(svc2.Close)
	waitFor(t, "the compression after the restart", func() bool { return len(e.gw.Compressions()) == 1 })
}

// A compaction that Hermes runs inside the turn (automatic) already did what
// the queued /compress asked for: when the turn ends the command resolves as
// already compacted and Hermes is not asked to compress a second time.
func TestQueuedCompressResolvesWhenTheTurnCompactedItself(t *testing.T) {
	t.Parallel()
	e := runningEnv(t, service.Options{})
	ctx := context.Background()
	ch, stop, err := e.svc.Attach(ctx, userAlice, backendPC, sRunning, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	next(t, ch)
	res, err := e.svc.Prompt(ctx, userAlice, backendPC, sRunning, "/compress")
	if err != nil || !res.Deferred {
		t.Fatalf("compress while running = %+v %v", res, err)
	}
	time.Sleep(50 * time.Millisecond)
	e.gw.Compact(sRunning, "[CONTEXT SUMMARY]:\n## Active Task\nx", 1)
	e.gw.FinishReply(sRunning, "done")
	evs := until(t, ch, hub.KindCommandDone)
	var done hub.HeldInput
	if err := json.Unmarshal(evs[len(evs)-1].Data, &done); err != nil || done.ID != res.ID || !strings.Contains(strings.ToLower(done.Message), "already compacted") {
		t.Fatalf("command.done = %+v %v, want an already compacted message", done, err)
	}
	time.Sleep(150 * time.Millisecond)
	if got := e.gw.Compressions(); len(got) != 0 {
		t.Fatalf("Hermes compressed again: %q", got)
	}
}
