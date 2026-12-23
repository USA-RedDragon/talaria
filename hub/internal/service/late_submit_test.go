package service_test

import (
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// Keeping a submit for reconciliation is not a receipt. A late refusal,
// expiry or drain must return its exact input, never report it as sent.
func TestUnconfirmedSubmitNotSent(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{hub.NotSentRefused, hub.NotSentTimeout, hub.NotSentShutdown} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			opts := service.Options{CallTimeout: 250 * time.Millisecond, StallAfter: time.Second, HoldTimeout: 2 * time.Second, HoldRetryMin: 5 * time.Second, HoldRetryMax: 5 * time.Second}
			if reason == hub.NotSentTimeout {
				opts.HoldTimeout = 200 * time.Millisecond
			}
			e := setup(t, opts)
			ch := attach(t, e.svc)
			release := e.gw.StallNext(gateway.MethodPromptSubmit)
			defer release()
			id := hub.NewSubmissionID()
			const text = "unconfirmed input"
			ctx := hub.WithSubmissionID(t.Context(), id)
			res, err := e.svc.Prompt(ctx, userAlice, backendPC, sLive, text)
			if err != nil || !res.Held || res.ID != id {
				t.Fatalf("prompt: %+v, %v", res, err)
			}
			switch reason {
			case hub.NotSentRefused:
				e.gw.RefuseSubmits(sLive, "admission_conflict")
				release()
			case hub.NotSentShutdown:
				e.svc.Drain()
			}
			events := until(t, ch, hub.KindInputNotSent)
			for _, ev := range events {
				if ev.Kind == hub.KindInputSent {
					t.Fatal("reported unconfirmed input as sent")
				}
			}
			in := held(t, events[len(events)-1])
			if in.ID != id || in.Text != text || in.Reason != reason || e.gw.Submits() != 0 {
				t.Fatalf("settlement = %+v, admissions = %d", in, e.gw.Submits())
			}
			if strings.Contains(in.Message, "may have received") != (reason != hub.NotSentRefused) {
				t.Fatalf("wrong certainty: %s", in.Message)
			}
		})
	}
}
