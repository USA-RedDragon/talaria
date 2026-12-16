package service_test

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

const (
	reviewKind = "leftovers_review"
	reviewText = "Review only these leftovers."
)

// reviewSubmits is the prompt.submit calls that carry the review's kind.
func reviewSubmits(e *env) []gatewaytest.Call {
	var out []gatewaytest.Call
	for _, c := range e.gw.Calls() {
		if c.Method == gateway.MethodPromptSubmit && c.Params["injected_kind"] == reviewKind {
			out = append(out, c)
		}
	}
	return out
}

// An idle chat gets the review at once, as an injected kind, never as the
// user's message, and the state says it runs until the turn ends.
func TestReviewLeftoversIdleChatRunsAtOnce(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	e.gw.HoldTurns = true
	ctx := context.Background()
	st, err := e.svc.ReviewLeftovers(ctx, userAlice, backendPC, sLive, reviewKind, reviewText)
	if err != nil || st.State != hub.ReviewRunning {
		t.Fatalf("review = %+v %v", st, err)
	}
	subs := reviewSubmits(e)
	if len(subs) != 1 || subs[0].Params["text"] != reviewText {
		t.Fatalf("submits = %+v", subs)
	}
	if got, err := e.svc.ReviewState(ctx, userAlice, backendPC, sLive); err != nil || got.State != hub.ReviewRunning {
		t.Fatalf("state during the turn = %+v %v", got, err)
	}
	e.gw.FinishTurn(sLive)
	waitFor(t, "the review to end", func() bool {
		got, err := e.svc.ReviewState(ctx, userAlice, backendPC, sLive)
		return err == nil && got.State == hub.ReviewIdle
	})
	if _, err := e.svc.ReviewLeftovers(ctx, userBob, backendPC, sLive, reviewKind, reviewText); err == nil {
		t.Fatal("bob reviewed alice's chat")
	}
}

// A chat that runs a turn is no error: the review waits in the command
// queue, once however often it is asked for, never shows in the chat, and
// goes out when the turn ends.
func TestReviewLeftoversBusyChatQueues(t *testing.T) {
	t.Parallel()
	e := runningEnv(t, service.Options{})
	e.gw.HoldTurns = true
	ctx := context.Background()
	ch, stop, err := e.svc.Attach(ctx, userAlice, backendPC, sRunning, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	next(t, ch)
	st, err := e.svc.ReviewLeftovers(ctx, userAlice, backendPC, sRunning, reviewKind, reviewText)
	if err != nil || st.State != hub.ReviewQueued {
		t.Fatalf("review of a busy chat = %+v %v", st, err)
	}
	if again, err := e.svc.ReviewLeftovers(ctx, userAlice, backendPC, sRunning, reviewKind, reviewText); err != nil || again.State != hub.ReviewQueued {
		t.Fatalf("asked again = %+v %v", again, err)
	}
	if got, _ := e.svc.ReviewState(ctx, userAlice, backendPC, sRunning); got.State != hub.ReviewQueued {
		t.Fatalf("state = %+v", got)
	}
	if n := len(reviewSubmits(e)); n != 0 {
		t.Fatalf("%d reviews submitted during the turn", n)
	}
	// The chat never shows it: not in a reload's snapshot, not as an event.
	if cmds := snapshotCommands(t, e); len(cmds) != 0 {
		t.Fatalf("a reload sees %+v", cmds)
	}
	e.gw.FinishReply(sRunning, "done")
	waitFor(t, "the review to go out", func() bool { return len(reviewSubmits(e)) == 1 })
	time.Sleep(150 * time.Millisecond)
	if n := len(reviewSubmits(e)); n != 1 {
		t.Fatalf("%d reviews submitted, want one", n)
	}
	for {
		select {
		case ev := <-ch:
			if slices.Contains([]string{hub.KindCommandQueued, hub.KindCommandStarted, hub.KindCommandDone}, ev.Kind) {
				var in hub.HeldInput
				_ = json.Unmarshal(ev.Data, &in)
				t.Fatalf("the chat saw %s %+v", ev.Kind, in)
			}
			continue
		default:
		}
		break
	}
	if got, _ := e.svc.ReviewState(ctx, userAlice, backendPC, sRunning); got.State == hub.ReviewQueued {
		t.Fatalf("state after it went out = %+v", got)
	}
}

// A chat that refuses the review reports why, and the state is not stuck.
func TestReviewLeftoversRefusedIsReported(t *testing.T) {
	t.Parallel()
	e := runningEnv(t, service.Options{})
	ctx := context.Background()
	if _, err := e.svc.ReviewLeftovers(ctx, userAlice, backendPC, sRunning, reviewKind, reviewText); err != nil {
		t.Fatal(err)
	}
	e.gw.RefuseSubmits(sRunning, "invalid_params")
	e.gw.FinishReply(sRunning, "done")
	waitFor(t, "the failure", func() bool {
		got, err := e.svc.ReviewState(ctx, userAlice, backendPC, sRunning)
		return err == nil && got.State == hub.ReviewFailed && got.Message != ""
	})
}

// The hub misses a turn's end (its subscription was dropped), and only the
// next snapshot says the chat is idle: a review that waited for the turn
// goes out then, not never.
func TestReviewLeftoversRunsWhenASnapshotShowsTheMissedTurnEnd(t *testing.T) {
	t.Parallel()
	e := runningEnv(t, service.Options{})
	e.gw.HoldTurns = true
	ctx := context.Background()
	ch, stop, err := e.svc.Attach(ctx, userAlice, backendPC, sRunning, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	next(t, ch)
	if st, err := e.svc.ReviewLeftovers(ctx, userAlice, backendPC, sRunning, reviewKind, reviewText); err != nil || st.State != hub.ReviewQueued {
		t.Fatalf("review of a busy chat = %+v %v", st, err)
	}
	e.gw.FinishReplyOffline(sRunning, "done")
	e.gw.RetireSubscriptions(ctx, sRunning)
	waitFor(t, "the review to go out after the snapshot", func() bool { return len(reviewSubmits(e)) == 1 })
}

// The hub misses the end of the review's own turn (its subscription was
// dropped) and only the next snapshot says the chat is idle: the review is
// over then, not "running" until reviewStartWait runs out.
func TestReviewLeftoversEndsWhenASnapshotShowsTheMissedTurnEnd(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	e.gw.HoldTurns = true
	ctx := context.Background()
	ch, stop, err := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	next(t, ch)
	if st, err := e.svc.ReviewLeftovers(ctx, userAlice, backendPC, sLive, reviewKind, reviewText); err != nil || st.State != hub.ReviewRunning {
		t.Fatalf("review = %+v %v", st, err)
	}
	e.gw.FinishReplyOffline(sLive, "done")
	e.gw.RetireSubscriptions(ctx, sLive)
	// The resubscription's snapshot is the hub's only word that the turn ended.
	waitFor(t, "the snapshot after the dropped subscription", func() bool {
		select {
		case ev := <-ch:
			return ev.Kind == hub.KindSnapshot
		default:
			return false
		}
	})
	if got, err := e.svc.ReviewState(ctx, userAlice, backendPC, sLive); err != nil || got.State != hub.ReviewIdle {
		t.Fatalf("state after the snapshot showed the turn over = %+v %v", got, err)
	}
}
