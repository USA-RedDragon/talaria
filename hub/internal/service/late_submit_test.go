package service_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// A voice stop consumes the input without admitting a turn. An empty
// answer confirms nothing and must not trigger a resend or report success.
func TestSubmitWithoutAdmission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		voice, delayed, lose bool
	}{
		{"voice", true, false, false},
		{"late-voice", true, true, false},
		{"replayed-voice", true, true, true},
		{"empty", false, false, false},
		{"late-empty", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t, service.Options{CallTimeout: 250 * time.Millisecond, StallAfter: time.Second})
			e.gw.SubmitResult = map[string]any{}
			if tc.voice {
				e.gw.SubmitResult["voice_stopped"] = true
			}
			ch := attach(t, e.svc)
			if tc.lose {
				e.gw.LoseNextSubmitAnswer()
			}
			var release func()
			if tc.delayed {
				release = e.gw.StallNext(gateway.MethodPromptSubmit)
				defer release()
			}
			id := hub.NewSubmissionID()
			ctx := hub.WithSubmissionID(t.Context(), id)
			res, err := e.svc.Prompt(ctx, userAlice, backendPC, sLive, "stop")
			switch {
			case tc.delayed:
				if err != nil || !res.Held || res.ID != id {
					t.Fatalf("hold: %+v %v", res, err)
				}
				release()
				checkControlEvent(t, ch, id, tc.voice)
			case tc.voice:
				if err != nil || res.Held || res.ID != id || res.Steered {
					t.Fatalf("voice: %+v %v", res, err)
				}
			case !errors.Is(err, hub.ErrDeliveryUnknown):
				t.Fatalf("empty: %+v %v", res, err)
			}
			checkControlFrames(t, e, id, tc.lose)
		})
	}
}

func checkControlEvent(t *testing.T, ch <-chan hub.Event, id string, voice bool) {
	t.Helper()
	for {
		ev := next(t, ch)
		if ev.Kind != hub.KindInputSent && ev.Kind != hub.KindInputNotSent {
			continue
		}
		in := held(t, ev)
		if in.ID != id || (ev.Kind == hub.KindInputSent) != voice {
			t.Fatalf("settled %s: %+v", ev.Kind, in)
		}
		if !voice && (in.Text != "stop" || in.Reason != hub.NotSentUnconfirmed || in.Message != hub.MsgDeliveryUnknown) {
			t.Fatalf("unconfirmed: %+v", in)
		}
		return
	}
}

func checkControlFrames(t *testing.T, e *env, id string, lose bool) {
	t.Helper()
	want := 1
	if lose {
		want++
	}
	frames := 0
	for _, call := range e.gw.Calls() {
		if call.Method == gateway.MethodPromptSubmit {
			frames++
			if call.Params["submission_id"] != id || call.Params["text"] != "stop" {
				t.Fatalf("changed input: %v", call.Params)
			}
		}
	}
	if frames != want || e.gw.Submits() != 0 {
		t.Fatalf("frames=%d, admissions=%d", frames, e.gw.Submits())
	}
}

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
			if strings.Contains(in.Message, "may have received") != (reason != hub.NotSentRefused) || strings.Contains(in.Message, "again") {
				t.Fatalf("wrong certainty: %s", in.Message)
			}
		})
	}
}
