package web

import (
	"context"
	"encoding/json"
	"sync"
)

// kindReadChanged is the page stream event that says a chat's read position
// changed. It goes only to the streams of the user whose position it is.
const kindReadChanged = "read.changed"

// Relay carries read.changed events to the other hub replicas that share a
// store (the store's PostgreSQL relay).
type Relay interface {
	Publish(ctx context.Context, msg []byte) error
	Listen(ctx context.Context, fn func([]byte), onErr func(error))
}

// readSubs are the streams that follow read.changed, by user.
type readSubs struct {
	mu   sync.Mutex
	subs map[string]map[*pushSub]struct{}
}

func newReadSubs() *readSubs { return &readSubs{subs: map[string]map[*pushSub]struct{}{}} }

// join puts sub on user's read.changed events; the func leaves.
func (r *readSubs) join(user string, sub *pushSub) func() {
	r.mu.Lock()
	if r.subs[user] == nil {
		r.subs[user] = map[*pushSub]struct{}{}
	}
	r.subs[user][sub] = struct{}{}
	r.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			defer r.mu.Unlock()
			delete(r.subs[user], sub)
			if len(r.subs[user]) == 0 {
				delete(r.subs, user)
			}
		})
	}
}

// send hands a read.changed message to each stream of user. A stream keeps the
// newest message per chat (the message's Key), so a burst in one chat is one
// event and a change in another chat is not lost.
func (r *readSubs) send(user string, m pushMsg) {
	r.mu.Lock()
	subs := make([]*pushSub, 0, len(r.subs[user]))
	for s := range r.subs[user] {
		subs = append(subs, s)
	}
	r.mu.Unlock()
	for _, s := range subs {
		s.put(m)
	}
}

// readEnvelope is a read.changed on the relay. Its keys do not clash with the
// held-prompt events the service sends on the same channel (those have a
// backend ID at the top level, this has none).
type readEnvelope struct {
	Origin string `json:"o"`
	Read   *struct {
		User  string          `json:"user"`
		State json.RawMessage `json:"state"`
	} `json:"rd"`
}

// readMsg makes the stream message of a read state.
func readMsg(st readState) (pushMsg, bool) {
	data, err := json.Marshal(st)
	if err != nil {
		return pushMsg{}, false
	}
	return pushMsg{Kind: kindReadChanged, Key: st.BackendID + "\x00" + st.SessionID + "\x00" + st.SubagentID, Data: data}, true
}

// publishRead tells the user's streams of this replica and, through the relay,
// of the others.
func (s *Server) publishRead(ctx context.Context, t readTarget, st readState) {
	pubCtx := context.WithoutCancel(ctx)
	if m, ok := readMsg(st); ok {
		s.readSubs.send(t.user, m)
	}
	if s.relay == nil {
		return
	}
	state, err := json.Marshal(st)
	if err != nil {
		return
	}
	msg, err := json.Marshal(readEnvelope{Origin: s.instance, Read: &struct {
		User  string          `json:"user"`
		State json.RawMessage `json:"state"`
	}{User: t.user, State: state}})
	if err != nil {
		return
	}
	go func() {
		if err := s.relay.Publish(pubCtx, msg); err != nil {
			s.log.Warn("relay a read position", "error", err.Error())
		}
	}()
}

// startReadRelay passes the read.changed events of other replicas on to this
// replica's streams, until the hub drains.
func (s *Server) startReadRelay() {
	if s.relay == nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-s.draining
		cancel()
	}()
	go s.relay.Listen(ctx, func(msg []byte) {
		var e readEnvelope
		if json.Unmarshal(msg, &e) != nil || e.Read == nil || e.Origin == s.instance || e.Read.User == "" {
			return
		}
		var st readState
		if json.Unmarshal(e.Read.State, &st) != nil {
			return
		}
		if m, ok := readMsg(st); ok {
			s.readSubs.send(e.Read.User, m)
		}
	}, func(err error) { s.log.Warn("read relay listener reconnecting", "error", err.Error()) })
}
