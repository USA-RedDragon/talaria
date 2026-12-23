package service

import (
	"errors"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// An admission may have arrived while the shared flusher was busy on a
// different session. Expiry and shutdown must not discard that receipt.
func TestReceiptBeforeHoldEnds(t *testing.T) {
	t.Parallel()
	const beforeHold = "before-hold"
	for _, name := range []string{"expiry", "drain", beforeHold} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			svc, gw := submitFixture(t)
			ch, stop, err := svc.Attach(t.Context(), submitOwner, "pc", "s1", 0)
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			b := svc.backends["pc"]
			b.holdMu.Lock()
			b.flushing = true
			b.holdMu.Unlock()
			release := gw.StallNext(gateway.MethodPromptSubmit)
			defer release()
			const text = "late receipt"
			id := hub.NewSubmissionID()
			var res hub.PromptResult
			_, cause := b.submit(t.Context(), "s1", id, text, nil, "")
			var pending *gateway.PendingSubmitError
			if !errors.As(cause, &pending) {
				t.Fatalf("submit: %v", cause)
			}
			hold := func() (hub.PromptResult, error) { return b.hold(submitOwner, "s1", id, text, nil, cause, "") }
			if name == beforeHold {
				svc.Drain()
			} else if res, err = hold(); err != nil || !res.Held {
				t.Fatalf("prompt: %+v, %v", res, err)
			}
			release()
			for ev := next(t, ch); ev.Kind != hub.KindMessageComplete; ev = next(t, ch) {
				if ev.Kind == hub.KindInputSent || ev.Kind == hub.KindInputNotSent {
					t.Fatalf("settled before the flusher ran: %s", ev.Kind)
				}
			}
			if name == beforeHold {
				res, err = hold()
				if err != nil || res.Held || res.ID != id || gw.Submits() != 1 || b.heldCount("s1") != 0 {
					t.Fatalf("drained after receipt: %+v, %v, admissions=%d", res, err, gw.Submits())
				}
				return
			}
			if name == "drain" {
				svc.Drain()
			} else {
				b.expire(res.HeldUntil)
			}
			ev := next(t, ch)
			for ev.Kind != hub.KindInputSent && ev.Kind != hub.KindInputNotSent {
				ev = next(t, ch)
			}
			if ev.Kind != hub.KindInputSent {
				t.Fatalf("already admitted, got %s: %s", ev.Kind, ev.Data)
			}
		})
	}
}

const submitOwner = "submit-owner"

func submitFixture(t *testing.T) (*Service, *gatewaytest.Gateway) {
	t.Helper()
	gw := gatewaytest.New("hub", "pw")
	t.Cleanup(gw.Close)
	gw.AddSession(&gatewaytest.Session{ID: "s1", Live: true})

	cfg := []config.Backend{{ID: "pc", URL: gw.URL(), Provider: "basic", Username: "hub", Password: "pw", Users: []string{submitOwner}}}
	svc := New(cfg, allowAll{}, Options{CallTimeout: 250 * time.Millisecond, StallAfter: time.Second})
	t.Cleanup(svc.Close)
	return svc, gw
}

// A flusher may have a snapshot of the old queue when drain runs. It
// must neither send a returned input nor return one it just sent.
func TestDrainDuringFlush(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"before-write", "after-answer"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			svc, gw := submitFixture(t)
			b := svc.backends["pc"]
			p := &heldPrompt{id: hub.NewSubmissionID(), user: submitOwner, text: "held"}
			b.holdMu.Lock()
			b.held["s1"] = []*heldPrompt{p}
			b.holdMu.Unlock()
			if name == "before-write" {
				svc.Drain()
				if err := b.submitHeld("s1", p); err == nil || gw.Submits() != 0 {
					t.Fatalf("sent returned prompt: %v, admissions=%d", err, gw.Submits())
				}
				return
			}
			err := b.submitHeld("s1", p)
			svc.Drain()
			if err != nil || gw.Submits() != 1 || b.heldCount("s1") != 1 {
				t.Fatalf("drain took the flusher's settlement: %v, admissions=%d held=%d", err, gw.Submits(), b.heldCount("s1"))
			}
			b.settle("s1", p, hub.KindInputSent, "", "")
		})
	}
}
