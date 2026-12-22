package service_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// A very long chat makes Hermes take long to answer session.resume. Several
// viewers opening it, and the hub's own timeouts, must not turn that into
// one resume after another: each one is a full read on Hermes' event loop.
func TestSlowResumeIsSentOnceForSeveralViewers(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{StallAfter: 200 * time.Millisecond, CallTimeout: 300 * time.Millisecond,
		LongCallTimeout: 10 * time.Second})
	e.gw.SlowResume(func(string) time.Duration { return 1500 * time.Millisecond })
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ch, stop, err := e.svc.Attach(context.Background(), userAlice, backendPC, sLive, 0)
			if err != nil {
				t.Errorf("attach: %v", err)
				return
			}
			defer stop()
			next(t, ch)
		}()
	}
	wg.Wait()
	if n := calls(e, gateway.MethodSessionResume); n != 1 {
		for _, c := range e.gw.Calls() {
			t.Logf("call %s %v", c.Method, c.Params)
		}
		t.Fatalf("session.resume calls = %d, want exactly 1 for 3 viewers", n)
	}
}

// Reading a quick-panel setting on a cold chat must not subscribe to it.
// In particular it must not take the same lock as the transcript's resume.
func TestYoloReadDoesNotResumeChat(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	on, err := e.svc.Yolo(t.Context(), userAlice, backendPC, sLive, nil)
	if err != nil || on {
		t.Fatalf("read yolo = %t, %v", on, err)
	}
	if n := calls(e, gateway.MethodSessionResume); n != 0 {
		t.Fatalf("read yolo made %d resumes, want none", n)
	}
	if n := calls(e, gateway.MethodConfigGet); n != 1 {
		t.Fatalf("read yolo made %d config.get calls, want one", n)
	}
}

// A request Hermes did not answer in time is not a restart: the text says
// what happened, and a restart is named only when Hermes said so.
func TestUnansweredCommandDoesNotSayRestarting(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{StallAfter: 100 * time.Millisecond, CallTimeout: 150 * time.Millisecond,
		LongCallTimeout: 300 * time.Millisecond})
	ctx := context.Background()
	if _, err := e.svc.Prompt(ctx, userAlice, backendPC, sLive, cmdUsage); err != nil {
		t.Fatal(err)
	}
	release := e.gw.StallNext(gateway.MethodSlashExec)
	t.Cleanup(release)
	res, err := e.svc.Prompt(ctx, userAlice, backendPC, sLive, cmdUsage)
	if err != nil || !res.Unconfirmed {
		t.Fatalf("res = %+v, %v; want an unconfirmed command, not a failure", res, err)
	}
	if strings.Contains(res.Output, "restarting") || !strings.Contains(res.Output, "did not answer within") {
		t.Fatalf("text = %q: it must say Hermes did not answer within a time, not that it restarts", res.Output)
	}
}

// A slash command Hermes answers slowly, within the long bound, is answered
// once, not failed and not run again.
func TestSlowCommandIsSentAndAnswered(t *testing.T) {
	e := setup(t, service.Options{StallAfter: 100 * time.Millisecond, CallTimeout: 150 * time.Millisecond,
		LongCallTimeout: 10 * time.Second})
	// Open the chat before the parallel phase. A cold websocket handshake
	// contending with the whole suite can hit the short call deadline before
	// slash.exec even starts; only the command should be slow here.
	ch, stop, err := e.svc.Attach(t.Context(), userAlice, backendPC, sLive, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	until(t, ch, hub.KindSnapshot)
	t.Parallel()
	e.gw.SlowCommand(600 * time.Millisecond)
	res, err := e.svc.Prompt(context.Background(), userAlice, backendPC, sLive, cmdUsage)
	if err != nil || !res.Command || res.Output != tokensAnswer {
		t.Fatalf("slow command = %+v, %v; want its answer", res, err)
	}
	if n := len(e.gw.Commands()); n != 1 {
		t.Fatalf("slash.exec ran %d times, want 1", n)
	}
}

// The page sends a command again under the same ID when it got no answer.
// Hermes must run it once, whether the first try is still running, is done,
// or was never answered.
func TestRepeatedCommandIDRunsOnce(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{StallAfter: 100 * time.Millisecond, CallTimeout: 150 * time.Millisecond,
		LongCallTimeout: 10 * time.Second})
	e.gw.SlowCommand(400 * time.Millisecond)
	ctx := hub.WithSubmissionID(context.Background(), "cmd-1")
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := e.svc.Prompt(ctx, userAlice, backendPC, sLive, cmdUsage)
			if err != nil || !res.Command {
				t.Errorf("prompt = %+v, %v", res, err)
			}
		}()
	}
	wg.Wait()
	if res, err := e.svc.Prompt(ctx, userAlice, backendPC, sLive, cmdUsage); err != nil || !res.Command || res.Output != tokensAnswer {
		t.Fatalf("after it ran = %+v, %v; want the same answer", res, err)
	}
	if n := len(e.gw.Commands()); n != 1 {
		t.Fatalf("slash.exec ran %d times for one ID, want 1", n)
	}
}

// A command Hermes never answered is not sent again under its ID: Hermes
// may have run it.
func TestUnansweredCommandIDIsNotSentAgain(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{StallAfter: 100 * time.Millisecond, CallTimeout: 150 * time.Millisecond,
		LongCallTimeout: 300 * time.Millisecond})
	ctx := hub.WithSubmissionID(context.Background(), "cmd-2")
	release := e.gw.StallNext(gateway.MethodSlashExec)
	t.Cleanup(release)
	for _, name := range []string{"try", "retry"} {
		if res, err := e.svc.Prompt(ctx, userAlice, backendPC, sLive, cmdUsage); err != nil || !res.Unconfirmed {
			t.Fatalf("%s = %+v, %v; want unconfirmed", name, res, err)
		}
	}
	release()
	waitFor(t, "the held command", func() bool { return len(e.gw.Commands()) > 0 })
	time.Sleep(200 * time.Millisecond)
	if n := len(e.gw.Commands()); n != 1 {
		t.Fatalf("slash.exec ran %d times for one ID, want 1", n)
	}
}

// A resume Hermes did not answer in time is not sent again at once by the
// next viewer: they share the failure until the backoff ends.
func TestFailedResumeBacksOff(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{StallAfter: 100 * time.Millisecond, CallTimeout: 150 * time.Millisecond,
		LongCallTimeout: 300 * time.Millisecond})
	e.gw.SlowResume(func(string) time.Duration { return 700 * time.Millisecond })
	for i := range 4 {
		_, stop, err := e.svc.Attach(context.Background(), userAlice, backendPC, sLive, 0)
		if err == nil {
			stop()
			t.Fatalf("attach %d worked against a resume that never answers", i)
		}
		if strings.Contains(err.Error(), "restarting") {
			t.Fatalf("err = %q: a slow resume is not a restart", err)
		}
	}
	time.Sleep(900 * time.Millisecond)
	if n := calls(e, gateway.MethodSessionResume); n != 1 {
		t.Fatalf("session.resume calls = %d, want 1: the later viewers wait out the backoff", n)
	}
}

func TestInputDoesNotInheritViewerResumeFailure(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{StallAfter: 100 * time.Millisecond, CallTimeout: 150 * time.Millisecond,
		LongCallTimeout: 300 * time.Millisecond})
	e.gw.SetCapabilities("resume-for-input-v1")
	e.gw.SlowResume(func(string) time.Duration { return 700 * time.Millisecond })
	ctx := context.Background()
	if _, stop, err := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0); err == nil {
		stop()
		t.Fatal("viewer unexpectedly attached")
	}
	e.gw.SlowResume(nil)
	if res, err := e.svc.Prompt(ctx, userAlice, backendPC, sLive, "deliver"); err != nil || res.Held {
		t.Fatalf("prompt failed after viewer timeout: %+v, %v", res, err)
	}
	if n := calls(e, gateway.MethodPromptSubmit); n != 1 {
		t.Fatalf("got %d submits, want one", n)
	}
}

func TestInputPromotesAlreadySentViewerResume(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	e.gw.SetCapabilities("resume-for-input-v1")
	started := make(chan struct{}, 1)
	e.gw.SlowResume(func(string) time.Duration {
		started <- struct{}{}
		return 500 * time.Millisecond
	})
	ctx := context.Background()
	view := make(chan error, 1)
	go func() {
		_, err := e.svc.PendingInputs(ctx, userAlice, backendPC, sLive)
		view <- err
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no viewer resume")
	}
	if _, err := e.svc.Prompt(ctx, userAlice, backendPC, sLive, "deliver"); err != nil {
		t.Fatal(err)
	}
	if err := <-view; err != nil {
		t.Fatal(err)
	}
	if calls(e, gateway.MethodSessionResume) != 1 || calls(e, gateway.MethodPromptSubmit) != 1 {
		t.Fatal("duplicated resume or input")
	}
	for _, c := range e.gw.Calls() {
		if c.Method == "$/prioritizeResume" && c.Params["session_id"] == sLive && c.Params["request_id"] != nil {
			return
		}
	}
	t.Fatal("input waited behind the viewer instead of promoting its outstanding resume")
}

const tokensAnswer = "Tokens: 42"
