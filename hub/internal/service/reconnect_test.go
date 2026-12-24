package service_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

const catchUpConnected = `{"connected":true}`

// Scale both production deadlines while retaining CallTimeout > StallAfter.
// One stalled replay after a successful resume must not discard the snapshot
// already on hand and make all watchers await another socket.
func TestCatchUpTimeoutKeepsSubscription(t *testing.T) {
	t.Parallel()
	t.Run("completed", func(t *testing.T) {
		t.Parallel()
		stalledCatchUp(t, false, false)
	})
	t.Run("running", func(t *testing.T) {
		t.Parallel()
		stalledCatchUp(t, true, false)
	})
	t.Run("socket-lost", func(t *testing.T) {
		t.Parallel()
		stalledCatchUp(t, false, true)
	})
}

func stalledCatchUp(t *testing.T, running, drop bool) {
	t.Helper()
	e := setup(t, service.Options{CallTimeout: 400 * time.Millisecond, StallAfter: 100 * time.Millisecond, LongCallTimeout: 2 * time.Second})
	ch, stop, err := e.svc.Attach(t.Context(), userAlice, backendPC, sLive, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	until(t, ch, hub.KindSnapshot)
	resuming, allowResume := e.gw.StallNextObserved(gateway.MethodSessionResume)
	defer allowResume()
	e.gw.DropConnections()
	select {
	case <-resuming:
	case <-time.After(5 * time.Second):
		t.Fatal("replacement socket never resumed")
	}
	const answer = "synthetic answer at the resume watermark"
	e.gw.StartElsewhere(sLive, "synthetic-input", "synthetic question", false, true)
	want := "synthetic question"
	if !running {
		e.gw.FinishReply(sLive, answer)
		want = answer
	}
	if row, ok := e.gw.Session(sLive); !ok || row.Running != running || len(row.Messages) == 0 || row.Messages[len(row.Messages)-1]["text"] != want {
		t.Fatalf("unexpected stored turn: %+v", row)
	}
	replaying, allowReplay := e.gw.StallNextObserved(gateway.MethodEventsSince)
	defer allowReplay()
	allowResume()
	select {
	case <-replaying:
	case <-time.After(5 * time.Second):
		t.Fatal("the post-resume recovery read never reached the replacement socket")
	}
	// A timeout must not force another reconnect. A real loss of the socket
	// must still retry after delivering the usable snapshot.
	if drop {
		e.gw.DropConnections()
	}
	events := until(t, ch, hub.KindSnapshot)
	for _, ev := range events {
		if ev.Kind == hub.KindMessageComplete || ev.Kind == hub.KindMessageStart {
			t.Fatalf("received another replay instead of the snapshot: %v", kinds(events))
		}
	}
	var snap hub.Snapshot
	if json.Unmarshal(events[len(events)-1].Data, &snap) != nil || snap.SessionID != sLive || snap.Running != running || len(snap.Messages) == 0 {
		t.Fatalf("invalid recovery snapshot: %+v", snap)
	}
	var row struct{ Text string }
	if err := json.Unmarshal(snap.Messages[len(snap.Messages)-1], &row); err != nil || row.Text != want {
		t.Fatalf("snapshot last row = %q, want %q", row.Text, want)
	}
	wantResumes := 2
	if drop {
		wantResumes++
		for {
			ev := next(t, ch)
			if ev.Kind == hub.KindBackendStatus && string(ev.Data) == catchUpConnected {
				break
			}
		}
	}
	e.gw.Publish(sLive, "tool.progress", map[string]any{kText: "still subscribed"})
	more := until(t, ch, "tool.progress")
	if text(t, more[len(more)-1]) != "still subscribed" {
		t.Fatalf("missing live marker: %v", kinds(more))
	}
	resumes := 0
	for _, call := range e.gw.Calls() {
		if call.Method == gateway.MethodSessionResume && call.Params["session_id"] == sLive {
			resumes++
		}
	}
	if resumes != wantResumes {
		t.Fatalf("got %d resumes, want %d", resumes, wantResumes)
	}
}
