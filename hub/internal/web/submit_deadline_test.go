package web_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

const deadlinePrompt = "submit once only"

// Shutdown between write and hold cannot promise a retry or a delivery.
func TestDrainDuringSubmit(t *testing.T) {
	t.Parallel()
	t.Run("late-answer", func(t *testing.T) {
		t.Parallel()
		drainDuringSubmit(t, false)
	})
	t.Run("lost-answer", func(t *testing.T) {
		t.Parallel()
		drainDuringSubmit(t, true)
	})
}

func drainDuringSubmit(t *testing.T, lose bool) {
	t.Helper()
	e := setupService(t, nil, func(o *service.Options) {
		o.CallTimeout = 500 * time.Millisecond
		o.StallAfter = 2 * time.Second
	})
	c := client(t)
	m := login(t, e, c)
	events, stop, err := e.svc.Attach(t.Context(), userAlice, "pc", "s1", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if lose {
		e.gw.LoseNextSubmitAnswer()
	}
	seen, release := e.gw.StallNextObserved(gateway.MethodPromptSubmit)
	defer release()
	drained := make(chan struct{})
	go func() {
		select {
		case <-seen:
			e.svc.Drain()
			e.ui.Drain()
			close(drained)
			if lose {
				release()
			}
		case <-t.Context().Done():
		}
	}()
	id := hub.NewSubmissionID()
	url := e.url + "/api/sessions/pc/s1/prompt"
	resp, body := post(t, c, url, m.CSRF, e.url, map[string]string{kText: deadlinePrompt, "id": id})
	select {
	case <-drained:
	default:
		t.Fatal("drain did not precede the response")
	}
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(body, "may have received") || strings.Contains(body, "again") {
		t.Errorf("unconfirmed delivery: HTTP %d %s", resp.StatusCode, body)
	}
	release()
	if lose {
		checkSubmitFrames(t, e, id, false)
		return
	}
	deadline := time.After(3 * time.Second)
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				t.Fatal("stream closed")
			}
			switch ev.Kind {
			case hub.KindInputHeld, hub.KindInputSent, hub.KindInputNotSent:
				t.Fatalf("never held, got %s", ev.Kind)
			case hub.KindMessageComplete:
				checkSubmitFrames(t, e, id, false)
				return
			}
		case <-deadline:
			t.Fatal("original prompt never completed")
		}
	}
}

func TestDrainBeforeSubmit(t *testing.T) {
	t.Parallel()
	e := setup(t)
	c := client(t)
	m := login(t, e, c)
	e.svc.Drain()
	resp, body := post(t, c, e.url+"/api/sessions/pc/s1/prompt", m.CSRF, e.url, map[string]string{kText: deadlinePrompt, "id": hub.NewSubmissionID()})
	if resp.StatusCode != http.StatusServiceUnavailable || strings.Contains(body, "may have received") || e.gw.Submits() != 0 {
		t.Fatalf("before write: HTTP %d %s, admissions=%d", resp.StatusCode, body, e.gw.Submits())
	}
}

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
			held := resp.StatusCode == http.StatusAccepted && json.Unmarshal([]byte(body), &res) == nil && res.Status == deadlineHeldStatus && res.ID == id && !res.HeldUntil.IsZero()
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

const deadlineHeldStatus = "held"

func TestHeldReplyCompletedBeforeGatewayResubscribe(t *testing.T) {
	t.Parallel()
	for _, evict := range []bool{false, true} {
		name := "retained"
		if evict {
			name = "evicted"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			heldReplyDuringResubscribe(t, evict)
		})
	}
}

func heldReplyDuringResubscribe(t *testing.T, evict bool) {
	t.Helper()
	e := setupService(t, nil, func(o *service.Options) {
		o.CallTimeout = 250 * time.Millisecond
		o.StallAfter = 2 * time.Second
		o.LongCallTimeout = 5 * time.Second
	})
	e.gw.HoldTurns = true
	const replayLimit = 512
	e.gw.ReplayMax = replayLimit
	c := client(t)
	m := login(t, e, c)
	url := e.url + "/api/sessions/pc/s1"
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/events?push=0", nil)
	if err != nil {
		t.Fatal(err)
	}
	sc := *c
	sc.Timeout = 0
	resp, err := sc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	stream := bufio.NewReader(resp.Body)
	readEvents(t, stream, hub.KindSnapshot)

	// Admit the original frame after the HTTP deadline, but lose its receipt.
	// Hold the replacement socket before it subscribes and finish the very
	// same turn in that window. The original HTTP SSE connection stays open.
	arrived, admit := e.gw.StallNextObserved(gateway.MethodPromptSubmit)
	defer admit()
	e.gw.LoseNextSubmitAnswer()
	id := hub.NewSubmissionID()
	posted, body := post(t, c, url+"/prompt", m.CSRF, e.url, map[string]string{kText: deadlinePrompt, "id": id})
	var held struct {
		ID, Status string
		HeldUntil  time.Time `json:"held_until"`
	}
	if posted.StatusCode != http.StatusAccepted || json.Unmarshal([]byte(body), &held) != nil || held.ID != id || held.Status != deadlineHeldStatus || held.HeldUntil.IsZero() {
		t.Fatalf("want held HTTP response: %d %s", posted.StatusCode, body)
	}
	select {
	case <-arrived:
	case <-ctx.Done():
		t.Fatal("original submit never reached the gateway")
	}
	resuming, subscribe := e.gw.StallNextObserved(gateway.MethodSessionResume)
	defer subscribe()
	admit()
	select {
	case <-resuming:
	case <-ctx.Done():
		t.Fatal("gateway did not reconnect")
	}
	if got := e.gw.Submits(); got != 1 {
		t.Fatalf("before resubscribe: %d admissions, want the original only", got)
	}
	// The reconnect's first replay succeeded before the turn completed. The
	// evicted arm exceeds the gateway's default replay event count before
	// its next read, so catching up by sequence is no longer possible.
	checkFirstAnsweredReplay(t, e)
	const reply = "reply while the hub is unsubscribed"
	e.gw.FinishReply("s1", reply)
	if row, ok := e.gw.Session("s1"); !ok || row.Running || len(row.Messages) != 2 || row.Messages[0]["text"] != deadlinePrompt || row.Messages[1]["text"] != reply {
		t.Fatalf("gateway did not store exactly the original prompt and its reply: %+v", row.Messages)
	}
	if evict {
		for range replayLimit {
			e.gw.Publish("s1", "tool.progress", map[string]any{sjToolID: "fixture"})
		}
	}
	subscribe()

	// The fake doesn't push catch-up during resume. When the range is still
	// retained the hub can recover its final by replay; on eviction only the
	// new authoritative snapshot can recover it. Both settle the held card
	// under the original ID without a second admission.
	events := readEvents(t, stream, hub.KindInputSent)
	got, seenHeld, finals, snapshots := checkHeldReplyEvents(t, events, id, reply)
	checkSubmitFrames(t, e, id, true)
	wantFinal, wantSnapshot := 1, 0
	if evict {
		wantFinal, wantSnapshot = 0, 1
	}
	if !seenHeld || finals != wantFinal || snapshots != wantSnapshot {
		t.Fatalf("original SSE got %v; want held, final=%d snapshot=%d, and settlement", got, wantFinal, wantSnapshot)
	}
}

func checkFirstAnsweredReplay(t *testing.T, e *hubEnv) {
	t.Helper()
	firstReplay := 0
	for _, call := range e.gw.Calls() {
		if call.Method == gateway.MethodEventsSince && call.Params["session_id"] == "s1" && !call.Answered.IsZero() {
			firstReplay++
		}
	}
	if firstReplay != 1 {
		t.Fatalf("got %d answered replays before resubscribe, want 1", firstReplay)
	}
}

func checkHeldReplyEvents(t *testing.T, events []sse, id, reply string) (kinds []string, held bool, finals, snapshots int) {
	t.Helper()
	kinds = make([]string, 0, len(events))
	for _, ev := range events {
		kinds = append(kinds, ev.kind)
		switch ev.kind {
		case hub.KindInputHeld, hub.KindInputSent:
			var in hub.HeldInput
			if json.Unmarshal(ev.data, &in) != nil || in.ID != id {
				t.Fatalf("unexpected %s: %s", ev.kind, ev.data)
			}
			held = held || ev.kind == hub.KindInputHeld
		case hub.KindMessageComplete:
			var end struct{ Text string }
			if json.Unmarshal(ev.data, &end) != nil || end.Text != reply {
				t.Fatalf("unexpected reply: %s", ev.data)
			}
			finals++
		case hub.KindSnapshot:
			var snap hub.Snapshot
			if ev.prov || json.Unmarshal(ev.data, &snap) != nil || snap.SessionID != "s1" || snap.BackendID != "pc" || snap.Running {
				t.Fatalf("replacement snapshot lacks the exact settled pair: %s", ev.data)
			}
			type row struct{ Role, Text string }
			rows := make([]row, 0, len(snap.Messages))
			for _, raw := range snap.Messages {
				var r row
				if err := json.Unmarshal(raw, &r); err != nil {
					t.Fatalf("snapshot row: %v", err)
				}
				rows = append(rows, r)
			}
			if !slices.Equal(rows, []row{{roleUser, deadlinePrompt}, {roleAssistant, reply}}) {
				t.Fatalf("replacement snapshot rows: %+v", rows)
			}
			snapshots++
		case hub.KindInputNotSent:
			t.Fatalf("unexpected %s: %s", ev.kind, ev.data)
		}
	}
	return kinds, held, finals, snapshots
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
