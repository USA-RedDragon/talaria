package web

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// kindActivityState carries a chat's Activity panel to its pages: the subagents and
// background commands (GET .../activity) and the plan (GET .../todos).
const kindActivityState = "activity.state"

// How soon after an event the activity is read (the rest of a burst comes with it),
// the least time between two reads, and how often it is read with no event while a
// subagent or a command runs (a command's output comes only from the read).
const (
	actSettle    = 300 * time.Millisecond
	actMinGap    = 3 * time.Second
	actLiveEvery = 60 * time.Second
)

// activityJSON is an activity.state push.
type activityJSON struct {
	Activity hub.ActivityState `json:"activity"`
	Todos    hub.TodoList      `json:"todos"`
	// TodosOK is false when the plan could not be read: the page keeps its own.
	TodosOK bool `json:"todos_ok"`
}

// activityWatcher is the optional part of a service that says when a chat's activity
// may have changed.
type activityWatcher interface {
	WatchActivity(ctx context.Context, backendID, sessionID string) <-chan struct{}
}

// joinChatTopics puts a chat's stream on the bus topic of that chat's activity, and
// returns the funcs that leave it.
func (s *Server) joinChatTopics(r *http.Request, sub *pushSub) []func() {
	a, ok := s.svc.(hub.Activity)
	w, ok2 := s.svc.(activityWatcher)
	if !ok || !ok2 {
		return nil
	}
	user, b, sid := userFrom(r), r.PathValue("backend"), r.PathValue("session")
	key := "act\x00" + user + "\x00" + b + "\x00" + sid
	//nolint:contextcheck // the producer is shared by the user's streams of the chat and outlives this one
	return []func(){s.push.join(key, sub, s.activityProducer(a, w, user, b, sid))}
}

// activityProducer pushes a chat's activity at once and again after each event that
// may change it, and every actLiveEvery while something runs.
func (s *Server) activityProducer(a hub.Activity, w activityWatcher, user, backendID, sessionID string) func(ctx context.Context, pub func(pushMsg)) {
	return func(ctx context.Context, pub func(pushMsg)) {
		changed := w.WatchActivity(ctx, backendID, sessionID)
		t, _ := s.svc.(hub.Todos)
		var last []byte
		var lastRead time.Time
		live := false
		for {
			st, err := a.Activity(ctx, user, backendID, sessionID)
			lastRead = time.Now()
			if err == nil {
				out := activityJSON{Activity: st, Todos: hub.TodoList{Todos: []hub.TodoItem{}}}
				if t != nil {
					if tl, err := t.Todos(ctx, user, backendID, sessionID, ""); err == nil {
						out.Todos, out.TodosOK = tl, true
					}
				} else {
					out.TodosOK = true
				}
				live = activityLive(st)
				if data, err := json.Marshal(out); err == nil && string(data) != string(last) {
					last = data
					pub(pushMsg{Kind: kindActivityState, Data: data})
				}
			}
			var every <-chan time.Time
			if live || err != nil {
				every = time.After(actLiveEvery)
			}
			select {
			case <-ctx.Done():
				return
			case <-changed:
			case <-every:
			}
			wait := max(actSettle, actMinGap-time.Since(lastRead))
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}
}

// activityLive is whether a subagent or a command of the activity runs.
func activityLive(st hub.ActivityState) bool {
	for _, sa := range st.Subagents {
		switch sa.Status {
		case "", "running", "queued", "spawn_requested", "waiting":
			return true
		}
	}
	for _, p := range st.Processes {
		if p.Running {
			return true
		}
	}
	return false
}
