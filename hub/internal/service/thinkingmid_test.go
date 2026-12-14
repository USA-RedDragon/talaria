package service_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// readThinking reads a viewer's events up to the turn's end and returns the
// thinking it was sent: the reasoning deltas and what a snapshot row holds.
func readThinking(t *testing.T, e *env, ch <-chan hub.Event, id string) string {
	t.Helper()
	e.gw.Publish(id, "message.delta", map[string]any{kText: "end."})
	e.gw.FinishReply(id, "whole")
	var b strings.Builder
	var seen []hub.Event
	defer func() {
		if t.Failed() {
			t.Logf("kinds: %v", kinds(seen))
		}
	}()
	for {
		ev := next(t, ch)
		seen = append(seen, ev)
		if ev.Kind == hub.KindMessageComplete {
			break
		}
		switch ev.Kind {
		case hub.KindReasoningDelta:
			b.WriteString(text(t, ev))
		case hub.KindSnapshot:
			b.WriteString(string(ev.Data))
		}
	}
	return b.String()
}

func thinkingTurn(e *env, id string, steps int) {
	e.gw.Publish(id, "message.start", map[string]any{})
	for i := range steps {
		e.gw.Publish(id, "reasoning.delta", map[string]any{kText: "THINK-" + string(rune('a'+i%26)) + " "})
		tid := "t" + string(rune('a'+i%26)) + strings.Repeat("0", i/26)
		e.gw.Publish(id, "tool.start", map[string]any{kToolID: tid, kName: toolTerm})
		e.gw.Publish(id, "tool.complete", map[string]any{kToolID: tid, kName: toolTerm, "result": "ok"})
	}
	e.gw.Publish(id, "message.delta", map[string]any{kText: "so far "})
}

// A chat opened mid-turn (cold, or warm after the hub's buffer dropped the
// turn's start) still shows all of the turn's thinking.
func TestOpenMidTurnKeepsTheThinking(t *testing.T) {
	t.Parallel()
	for _, warm := range []bool{false, true} {
		name := "cold"
		if warm {
			name = "warm"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			opts := service.Options{ViewerBuffer: 1 << 15}
			if warm {
				opts.RingSize = 32
			}
			e := setup(t, opts)
			e.gw.ReplayMax = 16
			e.gw.InflightTurn = true
			e.gw.AddSession(&gatewaytest.Session{ID: "s-think", Live: true, Running: !warm,
				Messages: []map[string]any{{kRole: roleUser, kText: "go"}}})
			var first <-chan hub.Event
			var stop1 func()
			if warm {
				var err error
				first, stop1, err = e.svc.Attach(context.Background(), userAlice, backendPC, "s-think", 0)
				if err != nil {
					t.Fatal(err)
				}
				until(t, first, hub.KindSnapshot)
				e.gw.SetRunning("s-think", true)
			}
			thinkingTurn(e, "s-think", 40)
			if warm {
				// The hub takes the events in on its own goroutine. Open the
				// chat only once the first viewer has seen the turn's last
				// event: by then the 32-event buffer has dropped the turn's
				// start, the state this case is about. Opened sooner, the
				// buffer is empty and the viewer gets one snapshot, then the
				// live events, which is also right but not what is tested.
				until(t, first, hub.KindMessageDelta)
				stop1()
			}
			ch, stop, err := e.svc.Attach(context.Background(), userAlice, backendPC, "s-think", 0)
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			var pre strings.Builder
			snaps := 1
			if warm {
				snaps = 2 // the held snapshot shows at once; the fresh one replaces it
			}
			for range snaps {
				ev := next(t, ch)
				for ev.Kind != hub.KindSnapshot {
					ev = next(t, ch)
				}
				pre.WriteString(string(ev.Data))
			}
			got := pre.String() + readThinking(t, e, ch, "s-think")
			for i := range 40 {
				if want := "THINK-" + string(rune('a'+i%26)) + " "; !strings.Contains(got, want) {
					t.Fatalf("thinking %d (%q) is missing from what the viewer got", i, want)
				}
			}
		})
	}
}

// The same after more than the 20000 events the hub's buffer keeps (the
// default RingSize): the turn's start is gone from it, every thought is shown.
func TestOpenAfterTheBufferOverflowsKeepsTheThinking(t *testing.T) {
	t.Parallel()
	const steps = 7100 // four events a step, 28400 in all
	e := setup(t, service.Options{ViewerBuffer: 1 << 17})
	e.gw.ReplayMax = 16
	e.gw.InflightTurn = true
	e.gw.AddSession(&gatewaytest.Session{ID: "s-big", Live: true,
		Messages: []map[string]any{{kRole: roleUser, kText: "go"}}})
	first, stop1, err := e.svc.Attach(context.Background(), userAlice, backendPC, "s-big", 0)
	if err != nil {
		t.Fatal(err)
	}
	until(t, first, hub.KindSnapshot)
	e.gw.SetRunning("s-big", true)
	thinkingTurn(e, "s-big", steps)
	// The hub takes the events in on its own goroutine, and under -race that
	// lags the test's publishing. Open the chat only once the first viewer
	// has seen the turn's last event: by then the buffer has overflowed, which
	// is the state this test is about. Opened sooner, the buffer still holds
	// the whole turn and a viewer is replayed it with no fresh snapshot.
	// Under -race on a small runner the backlog takes tens of seconds, so wait
	// against one generous deadline, not next's per-event one.
	deadline := time.After(3 * time.Minute)
	for seen := false; !seen; {
		select {
		case ev, ok := <-first:
			if !ok {
				t.Fatal("stream closed")
			}
			seen = ev.Kind == hub.KindMessageDelta
		case <-deadline:
			t.Fatal("timed out waiting for the turn to reach the hub")
		}
	}
	stop1()
	ch, stop, err := e.svc.Attach(context.Background(), userAlice, backendPC, "s-big", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	var pre strings.Builder
	snapDeadline := time.After(3 * time.Minute)
	for range 2 {
		for got := false; !got; {
			select {
			case ev, ok := <-ch:
				if !ok {
					t.Fatal("stream closed")
				}
				if ev.Kind == hub.KindSnapshot {
					pre.WriteString(string(ev.Data))
					got = true
				}
			case <-snapDeadline:
				t.Fatal("timed out waiting for the snapshots")
			}
		}
	}
	got := pre.String() + readThinking(t, e, ch, "s-big")
	for _, i := range []int{0, 1, steps / 2, steps - 1} {
		if want := "THINK-" + string(rune('a'+i%26)) + " "; !strings.Contains(got, want) {
			t.Fatalf("thought %d is missing from what the viewer got", i)
		}
	}
}
