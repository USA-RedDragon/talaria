package service_test

import (
	"context"
	"slices"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

const (
	sStop        = "s-stop"
	queuedFirst  = "first queued"
	queuedSecond = "second queued"
)

// stopSetup attaches to a running turn with two messages queued behind it
// from this client.
func stopSetup(t *testing.T, forward bool) (*env, func()) {
	t.Helper()
	e := setup(t, service.Options{})
	e.gw.QueueWhileRunning, e.gw.WithdrawOnStop, e.gw.ForwardStops = true, true, forward
	e.gw.AddSession(&gatewaytest.Session{ID: sStop, Title: "Stop", Live: true, Running: true, StartedAt: 1700,
		Messages: []map[string]any{{keyRole: roleUser, kText: "long job"}}})
	ctx := context.Background()
	ch, cancel, err := e.svc.Attach(ctx, userAlice, backendPC, sStop, 0)
	if err != nil {
		t.Fatal(err)
	}
	next(t, ch)
	for _, text := range []string{queuedFirst, queuedSecond} {
		if _, err := e.svc.Prompt(ctx, userAlice, backendPC, sStop, text); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "both messages to wait", func() bool {
		s, _ := e.gw.Session(sStop)
		return len(s.Pending) == 2
	})
	return e, cancel
}

func texts(w []hub.Withdrawn) []string {
	out := make([]string, 0, len(w))
	for _, x := range w {
		out = append(out, x.Text)
	}
	return out
}

// A Stop gives back every message it took back, in the order they were sent.
func TestInterruptReturnsTheWithdrawnQueuedMessages(t *testing.T) {
	t.Parallel()
	e, cancel := stopSetup(t, false)
	defer cancel()
	got, err := e.svc.Interrupt(context.Background(), userAlice, backendPC, sStop)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{queuedFirst, queuedSecond}; !slices.Equal(texts(got), want) {
		t.Fatalf("withdrawn = %v, want %v", texts(got), want)
	}
	for _, w := range got {
		if w.Kind != gateway.AdmissionQueued || w.ID == "" {
			t.Fatalf("withdrawn entry %+v lacks its kind or admission", w)
		}
	}
}

// A message queued from another device that this hub has not heard of comes
// back too: the gateway's list is what counts.
func TestInterruptReturnsAMessageTheHubNeverSaw(t *testing.T) {
	t.Parallel()
	e, cancel := stopSetup(t, false)
	defer cancel()
	e.gw.QueueSilently(sStop, "sub-elsewhere", "typed on the phone")
	got, err := e.svc.Interrupt(context.Background(), userAlice, backendPC, sStop)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{queuedFirst, queuedSecond, "typed on the phone"}; !slices.Equal(texts(got), want) {
		t.Fatalf("withdrawn = %v, want %v", texts(got), want)
	}
}

// A Stop the gateway forwards to the previous one (a carried turn) lists
// nothing and leaves its queue: the hub takes the queued messages back
// itself and returns them, and none runs afterward.
func TestInterruptAfterAHandoverStillReturnsTheQueuedMessages(t *testing.T) {
	t.Parallel()
	e, cancel := stopSetup(t, true)
	defer cancel()
	got, err := e.svc.Interrupt(context.Background(), userAlice, backendPC, sStop)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{queuedFirst, queuedSecond}; !slices.Equal(texts(got), want) {
		t.Fatalf("withdrawn = %v, want %v", texts(got), want)
	}
	if s, _ := e.gw.Session(sStop); len(s.Pending) != 0 {
		t.Fatalf("the gateway still queues %v: it runs after the Stop", s.Pending)
	}
}
