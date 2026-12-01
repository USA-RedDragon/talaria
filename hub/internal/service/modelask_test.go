package service_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

const kModelKey = "model"

func askPayload() map[string]any {
	return map[string]any{"operation": kModelKey, "status": gateway.StatusConfirmationRequired, "confirm": "tok-big",
		"target_model": modelBig, "target_provider": provLocal, "confirm_message": "big costs more per message.",
		"payload": map[string]any{kModelKey: modelBig, kProvider: provLocal}}
}

// confirmQuestions counts the confirmation questions among what a viewer receives in
// the next moment.
func confirmQuestions(t *testing.T, e *env, since int64) int {
	t.Helper()
	ch, stop, err := e.svc.Attach(context.Background(), userAlice, backendPC, sLive, since)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	n := 0
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return n
			}
			if ev.Kind == gateway.UpdatedEvent && strings.Contains(string(ev.Data), gateway.StatusConfirmationRequired) {
				n++
			}
		case <-time.After(400 * time.Millisecond):
			return n
		}
	}
}

// A question Hermes put to a model pick reaches a viewer that opens the
// chat after it was asked, exactly once, and not again after the pick is
// answered by a model change.
func TestModelAskIsOneRecordForEveryViewer(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	ctx := context.Background()
	ch, stop, err := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	next(t, ch)
	e.gw.Publish(sLive, gateway.UpdatedEvent, askPayload())
	until(t, ch, gateway.UpdatedEvent)
	for _, since := range []int64{0, hub.SinceNow} {
		if n := confirmQuestions(t, e, since); n != 1 {
			t.Fatalf("since %d: a viewer that opens later got the question %d times, want 1", since, n)
		}
	}
	e.gw.Publish(sLive, gateway.UpdatedEvent, map[string]any{"operation": kModelKey, kModelKey: modelBig, kProvider: provLocal})
	until(t, ch, gateway.UpdatedEvent)
	for _, since := range []int64{0, hub.SinceNow} {
		if n := confirmQuestions(t, e, since); n != 0 {
			t.Fatalf("since %d: the question came back %d times after the model changed", since, n)
		}
	}
}

// Answering the question through the hub ends it for every viewer, and a
// question that came as the answer to the pick is kept the same way.
func TestModelAskEndsWhenAnswered(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	e.gw.RequireConfirm(modelBig)
	ctx := context.Background()
	ch, stop, err := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	next(t, ch)
	change, err := e.svc.SetModel(ctx, userAlice, backendPC, sLive, provLocal, modelBig, "")
	if err != nil || change.Status != hub.ModelConfirm {
		t.Fatalf("pick = %+v, %v", change, err)
	}
	if n := confirmQuestions(t, e, hub.SinceNow); n != 1 {
		t.Fatalf("the pending question reached a new viewer %d times, want 1", n)
	}
	if change, err = e.svc.SetModel(ctx, userAlice, backendPC, sLive, provLocal, modelBig, change.Confirm); err != nil || change.Status != hub.ModelChanged {
		t.Fatalf("confirmed pick = %+v, %v", change, err)
	}
	for _, since := range []int64{0, hub.SinceNow} {
		if n := confirmQuestions(t, e, since); n != 0 {
			t.Fatalf("since %d: the answered question came back %d times", since, n)
		}
	}
}
