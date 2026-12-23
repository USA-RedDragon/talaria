package web_test

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

const deadlinePrompt = "submit once only"

// A long resume on the shared connection keeps the shorter submit deadline
// from closing it. The gateway processes the submitted frame AFTER HTTP
// returns. A held message must reconcile that answer, not send a second frame.
func TestPromptBehindResume(t *testing.T) {
	t.Parallel()
	for _, lose := range []bool{false, true} {
		name := "late-answer"
		if lose {
			name = "reconnect"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := setupService(t, nil, func(o *service.Options) {
				o.CallTimeout = 250 * time.Millisecond
				o.StallAfter = 100 * time.Millisecond
				o.LongCallTimeout = 5 * time.Second
			})
			c := client(t)
			m := login(t, e, c)
			events, stop, err := e.svc.Attach(t.Context(), userAlice, "pc", "s1", 0)
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			e.gw.AddSession(&gatewaytest.Session{ID: "older", Live: true})
			entered, release := make(chan struct{}, 1), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			e.gw.SlowResume(func(id string) time.Duration {
				if id == "older" {
					select {
					case entered <- struct{}{}:
					default:
					}
					<-release
				}
				return 0
			})
			done := make(chan error, 1)
			go func() {
				_, cancel, err := e.svc.Attach(t.Context(), userAlice, "pc", "older", 0)
				if err == nil {
					cancel()
				}
				done <- err
			}()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("resume did not start")
			}
			if lose {
				e.gw.LoseNextSubmitAnswer()
			}
			id := hub.NewSubmissionID()
			resp, body := post(t, c, e.url+"/api/sessions/pc/s1/prompt", m.CSRF, e.url, map[string]string{kText: deadlinePrompt, "id": id})
			before := e.gw.Submits()
			unblock()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if before != 0 {
				t.Fatal("submit did not wait behind resume")
			}
			var res struct {
				ID, Status string
				HeldUntil  time.Time `json:"held_until"`
			}
			held := resp.StatusCode == http.StatusAccepted && json.Unmarshal([]byte(body), &res) == nil && res.Status == "held" && res.ID == id && !res.HeldUntil.IsZero()
			deadline := time.After(5 * time.Second)
			seenHeld := false
			for {
				select {
				case ev, ok := <-events:
					if !ok {
						t.Fatal("stream ended")
					}
					if !held && ev.Kind == "message.complete" {
						t.Fatalf("HTTP %d %s, then message.complete with %d admissions", resp.StatusCode, body, e.gw.Submits())
					}
					switch ev.Kind {
					case hub.KindInputHeld, hub.KindInputSent, hub.KindInputNotSent:
						var in hub.HeldInput
						if json.Unmarshal(ev.Data, &in) != nil || in.ID != id {
							t.Fatalf("unexpected event %s: %s", ev.Kind, ev.Data)
						}
						if ev.Kind == hub.KindInputHeld {
							seenHeld = true
							continue
						}
						if ev.Kind != hub.KindInputSent || !seenHeld || !held {
							t.Fatalf("HTTP %d %s, held event %v, settlement %s", resp.StatusCode, body, seenHeld, ev.Kind)
						}
						checkSubmitFrames(t, e, id, lose)
						return
					}
				case <-deadline:
					t.Fatalf("HTTP %d %s, held event %v, %d admissions; no settlement", resp.StatusCode, body, seenHeld, e.gw.Submits())
				}
			}
		})
	}
}

func checkSubmitFrames(t *testing.T, e *hubEnv, id string, lose bool) {
	t.Helper()
	want := 1
	if lose {
		want++
	}
	frames := 0
	for _, call := range e.gw.Calls() {
		if call.Method != gateway.MethodPromptSubmit {
			continue
		}
		frames++
		if call.Params["submission_id"] != id || call.Params[kText] != deadlinePrompt || call.Params["session_id"] != "s1" {
			t.Fatalf("changed submission: %v", call.Params)
		}
	}
	if frames != want || e.gw.Submits() != 1 {
		t.Fatalf("%d frames, %d admissions; want %d, 1", frames, e.gw.Submits(), want)
	}
}

func TestResumeDeadlineBeforePrompt(t *testing.T) {
	t.Parallel()
	e := setupService(t, nil, func(o *service.Options) {
		o.CallTimeout = 250 * time.Millisecond
		o.LongCallTimeout = o.CallTimeout
		o.StallAfter = time.Second
	})
	c := client(t)
	m := login(t, e, c)
	release := e.gw.StallNext(gateway.MethodSessionResume)
	defer release()
	resp, body := post(t, c, e.url+"/api/sessions/pc/s1/prompt", m.CSRF, e.url, map[string]string{kText: "never", "id": hub.NewSubmissionID()})
	release()
	if resp.StatusCode != http.StatusBadGateway || e.gw.Submits() != 0 {
		t.Fatalf("resume failure: HTTP %d %s, admissions=%d", resp.StatusCode, body, e.gw.Submits())
	}
	// Cross a second submit on this connection: the first input cannot be
	// hiding behind the stalled resume or held ahead of this one.
	id := hub.NewSubmissionID()
	resp, body = post(t, c, e.url+"/api/sessions/pc/s1/prompt", m.CSRF, e.url, map[string]string{kText: deadlinePrompt, "id": id})
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("post-resume control: HTTP %d %s", resp.StatusCode, body)
	}
	checkSubmitFrames(t, e, id, false)
}
