package service_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// page replays what the chat page draws of a stream: a snapshot starts the
// log over with its stored assistant rows; each delta adds to the open
// reply; message.complete closes it.
type page struct {
	t     *testing.T
	rows  []string
	open  *strings.Builder
	trace []string
}

func (p *page) take(ev hub.Event) {
	switch ev.Kind {
	case hub.KindSnapshot:
		p.rows, p.open = nil, nil
		var s struct {
			Messages []struct {
				Role string `json:"role"`
				Text string `json:"text"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(ev.Data, &s); err != nil {
			p.t.Fatal(err)
		}
		for _, m := range s.Messages {
			if m.Role == roleAsst {
				p.rows = append(p.rows, m.Text)
			}
		}
	case hub.KindMessageDelta:
		if p.open == nil {
			p.open = &strings.Builder{}
			p.rows = append(p.rows, "")
		}
		p.open.WriteString(text(p.t, ev))
		p.rows[len(p.rows)-1] = p.open.String()
	case hub.KindMessageComplete:
		same := false
		for _, r := range p.rows {
			same = same || hub.SameText(r) == hub.SameText(text(p.t, ev))
		}
		if p.open == nil && text(p.t, ev) != "" && !same {
			p.rows = append(p.rows, text(p.t, ev))
		}
		p.open = nil
	}
	p.trace = append(p.trace, ev.Kind)
}

func (p *page) drain(ch <-chan hub.Event, d time.Duration) {
	for {
		select {
		case ev, ok := <-ch:
			if !ok {
				return
			}
			p.take(ev)
		case <-time.After(d):
			return
		}
	}
}

const listReply = "No. All three are doing real work right now.\n\n- **Hub tests:** green at 1:52 PM.\n- **Chat-list speed:** the lane is rolling out.\n- **Dup fix:** this one.\n"

// A reply that streams across a drop of the gateway connection shows once,
// with the text Hermes stored.
func TestStreamAcrossGatewayDropShowsReplyOnce(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"drop", "restart"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			e := setup(t, service.Options{})
			ctx := context.Background()
			id := "s-drop-" + mode
			e.gw.AddSession(&gatewaytest.Session{ID: id, Live: true, Running: true,
				Messages: []map[string]any{{kRole: roleUser, kText: "are they busy?"}}})
			ch, stop, err := e.svc.Attach(ctx, userAlice, backendPC, id, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer stop()
			pg := &page{t: t}
			pg.take(next(t, ch))
			parts := []string{"No. All three are doing real work right now.\n", "\n- **Hub tests:** green at 1:52 PM.", "\n- **Chat-list speed:** the lane ", "is rolling out.\n- **Dup fix:** this one.\n"}
			e.gw.Publish(id, "message.start", map[string]any{})
			for _, d := range parts[:2] {
				e.gw.Publish(id, "message.delta", map[string]any{kText: d})
			}
			pg.drain(ch, 200*time.Millisecond)
			if mode == "drop" {
				e.gw.DropConnections()
			} else {
				e.gw.RestartConnections()
			}
			time.Sleep(300 * time.Millisecond)
			for _, d := range parts[2:] {
				e.gw.Publish(id, "message.delta", map[string]any{kText: d})
			}
			e.gw.FinishReply(id, listReply)
			pg.drain(ch, 1500*time.Millisecond)
			if len(pg.rows) != 1 || pg.rows[0] != listReply {
				t.Fatalf("page shows %q, want one reply %q; trace %v", pg.rows, listReply, pg.trace)
			}
		})
	}
}

// A chat opened (or resumed after a gateway restart) in the moment between
// Hermes storing the final reply and ending the turn gets the stored row in
// its snapshot and the turn's deltas after it: the reply shows once.
func TestSnapshotWithStoredReplyOfRunningTurnShowsItOnce(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	id := "s-stored-running"
	e.gw.AddSession(&gatewaytest.Session{ID: id, Live: true, Running: true,
		Messages: []map[string]any{{kRole: roleUser, kText: "are they busy?"}}})
	e.gw.Publish(id, "message.start", map[string]any{})
	for _, d := range []string{"No. All three are doing real work right now.\n", "\n- **Hub tests:** green at 1:52 PM.", "\n- **Chat-list speed:** the lane ", "is rolling out.\n- **Dup fix:** this one.\n"} {
		e.gw.Publish(id, "message.delta", map[string]any{kText: d})
	}
	e.gw.StoreReply(id, listReply)
	ch, stop, err := e.svc.Attach(context.Background(), userAlice, backendPC, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	pg := &page{t: t}
	pg.drain(ch, 500*time.Millisecond)
	e.gw.FinishReply(id, listReply)
	pg.drain(ch, 500*time.Millisecond)
	if len(pg.rows) != 1 || pg.rows[0] != listReply {
		t.Fatalf("page shows %q, want one reply; trace %v", pg.rows, pg.trace)
	}
}
