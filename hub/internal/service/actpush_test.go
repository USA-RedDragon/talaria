package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

const (
	keySubID   = "subagent_id"
	subA1      = "sa-1"
	evSubStart = "subagent.start"
)

func woke(ch <-chan struct{}, within time.Duration) bool {
	select {
	case <-ch:
		return true
	case <-time.After(within):
		return false
	}
}

// A chat's activity watchers wake on the events that change its subagents, background
// work or plan, and not on each step of a subagent (the page reads those itself).
func TestActivityWatchersWakeOnLifecycleEventsOnly(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	ch, stop, err := e.svc.Attach(hub.WithCached(context.Background()), userAlice, backendPC, sLive, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	go func() {
		for range ch {
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := e.svc.WatchActivity(ctx, backendPC, sLive)
	e.gw.Publish(sLive, "subagent.tool", map[string]any{keySubID: subA1, "tool_name": "terminal"})
	e.gw.Publish(sLive, "subagent.thinking", map[string]any{keySubID: subA1, kText: "hm"})
	if woke(w, 300*time.Millisecond) {
		t.Fatal("a subagent's step woke the activity watchers")
	}
	for _, kind := range []string{evSubStart, "subagent.complete", "todo.updated", "message.complete"} {
		e.gw.Publish(sLive, kind, map[string]any{keySubID: subA1})
		if !woke(w, 2*time.Second) {
			t.Fatalf("%s did not wake the activity watchers", kind)
		}
	}
	e.gw.Publish(sLive, "tool.complete", map[string]any{"name": "read_file"})
	if woke(w, 300*time.Millisecond) {
		t.Fatal("a read_file result woke the activity watchers")
	}
	e.gw.Publish(sLive, "tool.complete", map[string]any{"name": "terminal"})
	if !woke(w, 2*time.Second) {
		t.Fatal("a terminal result (it may have started a background command) did not wake the watchers")
	}
}

// Hermes's pause switch is read once and kept: a chat's activity read asks
// delegation.status only when the hub does not know it.
func TestActivityReadsThePauseSwitchOnce(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	ctx := context.Background()
	for range 4 {
		if _, err := e.svc.Activity(ctx, userAlice, backendPC, sLive); err != nil {
			t.Fatal(err)
		}
	}
	if n := calls(e, gateway.MethodDelegationStatus); n != 1 {
		t.Fatalf("delegation.status read %d times for 4 activity reads", n)
	}
	if _, err := e.svc.PauseSubagents(ctx, userAlice, backendPC, sLive, true); err != nil {
		t.Fatal(err)
	}
	st, err := e.svc.Activity(ctx, userAlice, backendPC, sLive)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Paused {
		t.Fatal("the activity does not show the pause just set")
	}
}
