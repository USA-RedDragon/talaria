package service

import (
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
	for _, drain := range []bool{false, true} {
		name := "expiry"
		if drain {
			name = "drain"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			gw := gatewaytest.New("hub", "pw")
			defer gw.Close()
			gw.AddSession(&gatewaytest.Session{ID: "s1", Live: true})
			const owner = "submit-owner"
			cfg := []config.Backend{{ID: "pc", URL: gw.URL(), Provider: "basic", Username: "hub", Password: "pw", Users: []string{owner}}}
			svc := New(cfg, allowAll{}, Options{CallTimeout: 250 * time.Millisecond, StallAfter: time.Second})
			defer svc.Close()
			ch, stop, err := svc.Attach(t.Context(), owner, "pc", "s1", 0)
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
			res, err := svc.Prompt(t.Context(), owner, "pc", "s1", "late receipt")
			if err != nil || !res.Held {
				t.Fatalf("prompt: %+v, %v", res, err)
			}
			release()
			for ev := next(t, ch); ev.Kind != hub.KindMessageComplete; ev = next(t, ch) {
				if ev.Kind == hub.KindInputSent || ev.Kind == hub.KindInputNotSent {
					t.Fatalf("settled before the flusher ran: %s", ev.Kind)
				}
			}
			if drain {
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
