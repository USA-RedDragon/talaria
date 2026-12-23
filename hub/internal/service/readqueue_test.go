package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// Refuse every history page until both controls and the interrupt event
// have made it through the very same socket. Each page has its own cursor.
func TestReadQueueControlsDuringBackoff(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	e.gw.HoldTurns = true
	const pages = 12
	archive := &gatewaytest.Session{ID: "archive"}
	for i := range pages {
		archive.Messages = append(archive.Messages, map[string]any{keyRole: roleUser, kText: strconv.Itoa(i)})
	}
	e.gw.AddSession(archive)
	ctx := t.Context()
	ch, stop, err := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	next(t, ch)
	e.gw.RefuseCalls(gateway.MethodTranscript, "read_queue_full")
	type page struct {
		index  int
		rows   []json.RawMessage
		cursor string
		err    error
	}
	done := make(chan page, pages)
	for i := range pages {
		go func() {
			rows, cursor, err := e.svc.TranscriptPage(ctx, userAlice, backendPC, archive.ID, "", strconv.Itoa(i), gateway.OrderOldest, 1)
			done <- page{i, rows, cursor, err}
		}()
	}
	waitFor(t, "each cursor refused", func() bool {
		seen := map[any]bool{}
		for _, c := range e.gw.Calls() {
			if c.Method == gateway.MethodTranscript && !c.Answered.IsZero() {
				seen[c.Params["cursor"]] = true
			}
		}
		return len(seen) == pages
	})
	start := time.Now()
	if r, err := e.svc.Prompt(ctx, userAlice, backendPC, sLive, "long job"); err != nil || r.Held {
		t.Fatalf("submit=%+v err=%v", r, err)
	}
	// Observe the turn's generation before using its Stop fence.
	e.gw.Publish(sLive, "message.start", map[string]any{})
	until(t, ch, "message.start")
	if _, err := e.svc.Interrupt(ctx, userAlice, backendPC, sLive); err != nil {
		t.Fatal(err)
	}
	events := until(t, ch, hub.KindMessageComplete)
	if string(events[len(events)-1].Data) != `{"status":"interrupted","text":""}` {
		t.Fatalf("lost interrupt: %v", events)
	}
	elapsed := time.Since(start)
	if elapsed > time.Second || len(done) != 0 {
		t.Errorf("submit + Stop + event took %v; %d reads already ended", elapsed, len(done))
	}
	e.gw.RefuseCalls(gateway.MethodTranscript, "")
	for range pages {
		p := <-done
		var row struct{ Text string }
		if p.err != nil || len(p.rows) != 1 || json.Unmarshal(p.rows[0], &row) != nil || row.Text != strconv.Itoa(p.index) || p.cursor != strconv.Itoa(p.index+1) {
			t.Errorf("page %d: rows=%s next=%q err=%v", p.index, p.rows, p.cursor, p.err)
		}
	}
	n := calls(e, gateway.MethodTranscript)
	t.Logf("submit + Stop + event %v, %d page requests including retries, %d connections", elapsed, n, e.gw.Opened())
	if n < 2*pages || n > 6*pages || e.gw.Opened() != 1 || calls(e, gateway.MethodPromptSubmit) != 1 || calls(e, gateway.MethodInterrupt) != 1 {
		t.Fatal("unexpected attempts, replay or reconnect")
	}
}

func TestReadQueueHistoryRespectsCaller(t *testing.T) {
	t.Parallel()
	for _, deadline := range []bool{false, true} {
		name := "cancel"
		if deadline {
			name = "deadline"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := setup(t, service.Options{})
			e.gw.RefuseCalls(gateway.MethodTranscript, "read_queue_full")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := context.Canceled
			if deadline {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, 200*time.Millisecond)
				defer stop()
				want = context.DeadlineExceeded
			}
			done := make(chan error, 1)
			go func() {
				_, _, err := e.svc.TranscriptPage(ctx, userAlice, backendPC, sLive, "", "", gateway.OrderLatest, 1)
				done <- err
			}()
			waitFor(t, "refused history read", func() bool {
				for _, c := range e.gw.Calls() {
					if c.Method == gateway.MethodTranscript && !c.Answered.IsZero() {
						return true
					}
				}
				return false
			})
			if !deadline {
				cancel()
			}
			select {
			case err := <-done:
				if !errors.Is(err, want) {
					t.Fatalf("history: %v, want %v", err, want)
				}
			case <-time.After(500 * time.Millisecond):
				t.Fatal("history outlived the caller during queue backoff")
			}
			n := calls(e, gateway.MethodTranscript)
			if n < 1 || n > 3 {
				t.Fatalf("history attempts = %d", n)
			}
			if _, err := e.svc.Sessions(t.Context(), userAlice); err != nil || e.gw.Opened() != 1 {
				t.Fatalf("list after history: %v, connections=%d", err, e.gw.Opened())
			}
		})
	}
}

// A page deadline can exceed the stall threshold without exhausting the
// service's own budget. The caller leaving must not end a shared socket.
func TestReadQueuePageDeadlineKeepsConnection(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{StallAfter: 50 * time.Millisecond, CallTimeout: 2 * time.Second})
	if _, err := e.svc.Sessions(t.Context(), userAlice); err != nil {
		t.Fatal(err)
	}
	release := e.gw.StallNext(gateway.MethodTranscript)
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, _, err := e.svc.TranscriptPage(ctx, userAlice, backendPC, sLive, "", "", gateway.OrderLatest, 1)
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, gateway.ErrStalled) {
		t.Errorf("page deadline: %v", err)
	}
	release()
	if _, err := e.svc.Sessions(t.Context(), userAlice); err != nil || e.gw.Opened() != 1 {
		t.Fatalf("list after page deadline: %v, connections=%d", err, e.gw.Opened())
	}
	if n := calls(e, gateway.MethodTranscript); n != 1 {
		t.Fatalf("page attempts = %d, want 1", n)
	}
}

func TestReadQueueSharedListExhaustion(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	e.gw.RefuseCalls(gateway.MethodSessionList, "read_queue_full")
	// The first caller can leave without cancelling another caller's shared list.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := e.svc.Sessions(ctx, userAlice); done <- err }()
	waitFor(t, "first list refusal", func() bool { return calls(e, gateway.MethodSessionList) > 0 })
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("list cancellation = %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("list waiter stuck during backoff")
	}
	rows, err := e.svc.Sessions(t.Context(), userAlice)
	ue := hub.Unreachable(err)
	if ue == nil || ue.Backends[backendPC] == "" || ue.Down[backendPC] || len(rows) != 0 {
		t.Errorf("cold overloaded list should fail without marking the agent down: rows=%v err=%+v", rows, ue)
	}
	if n := calls(e, gateway.MethodSessionList); n != 6 {
		t.Errorf("list attempts = %d, want 6 across both callers", n)
	}
	e.gw.RefuseCalls(gateway.MethodSessionList, "")
	if rows, err := e.svc.Sessions(t.Context(), userAlice); err != nil || len(rows) != 2 || e.gw.Opened() != 1 {
		t.Fatalf("after overload: rows=%v err=%v connections=%d", rows, err, e.gw.Opened())
	}
}
