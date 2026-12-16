package web

import (
	"context"
	"encoding/json"
	"sync"
)

// The hub tells an open page about changes over the page's chat stream
// instead of the page asking every few seconds: the chat list, the open
// chat's activity. A topic (one user's chat list, one chat's activity) has
// one producer while any stream follows it, however many tabs do, and each
// message is the whole state of its kind, so a stream that is slow to
// write keeps only the newest of each kind.

// pushMsg is one message of a topic: Kind is the event kind the page
// reads, Data its whole state.
type pushMsg struct {
	Kind string
	// Key tells apart messages of one kind that are about different things
	// (the chats of read.changed); "" for a kind with one message.
	Key  string
	Data json.RawMessage
}

// pushSub is one stream's place on the bus. ready has a value when take
// has something.
type pushSub struct {
	ready chan struct{}
	mu    sync.Mutex
	// pending holds the newest message of each kind not yet taken, in the
	// order the kinds first came.
	pending []pushMsg
}

func newPushSub() *pushSub { return &pushSub{ready: make(chan struct{}, 1)} }

func (s *pushSub) put(m pushMsg) {
	s.mu.Lock()
	replaced := false
	for i := range s.pending {
		if s.pending[i].Kind == m.Kind && s.pending[i].Key == m.Key {
			s.pending[i], replaced = m, true
			break
		}
	}
	if !replaced {
		s.pending = append(s.pending, m)
	}
	s.mu.Unlock()
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

// take returns and clears what waits.
func (s *pushSub) take() []pushMsg {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.pending
	s.pending = nil
	return out
}

// pushBus holds the topics that streams follow.
type pushBus struct {
	mu     sync.Mutex
	topics map[string]*pushTopic
}

type pushTopic struct {
	subs map[*pushSub]struct{}
	// last is the newest message of each kind, for a stream that joins later.
	last   []pushMsg
	cancel context.CancelFunc
	// done closes when the producer has returned.
	done chan struct{}
}

// join puts s on topic key; the first sub starts produce, which runs until
// the last one leaves (its ctx ends) and sends with pub. A sub that joins
// a running topic gets the topic's last messages at once. The returned
// func leaves, and returns once the topic's producer, if that sub was the
// last, has returned: no producer outlives the stream that started it.
func (b *pushBus) join(key string, s *pushSub, produce func(ctx context.Context, pub func(pushMsg))) func() {
	b.mu.Lock()
	if b.topics == nil {
		b.topics = map[string]*pushTopic{}
	}
	t := b.topics[key]
	if t == nil {
		ctx, cancel := context.WithCancel(context.Background())
		t = &pushTopic{subs: map[*pushSub]struct{}{}, cancel: cancel, done: make(chan struct{})}
		b.topics[key] = t
		go func() {
			defer close(t.done)
			produce(ctx, func(m pushMsg) { b.publish(key, t, m) })
		}()
	}
	t.subs[s] = struct{}{}
	for _, m := range t.last {
		s.put(m)
	}
	b.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			b.mu.Lock()
			delete(t.subs, s)
			last := len(t.subs) == 0 && b.topics[key] == t
			if last {
				delete(b.topics, key)
				t.cancel()
			}
			b.mu.Unlock()
			// Not under b.mu: the producer's publish takes it.
			if last {
				<-t.done
			}
		})
	}
}

// publish sends m to every sub of t and keeps it as t's last of its kind.
func (b *pushBus) publish(key string, t *pushTopic, m pushMsg) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.topics[key] != t {
		return
	}
	kept := false
	for i := range t.last {
		if t.last[i].Kind == m.Kind {
			t.last[i], kept = m, true
		}
	}
	if !kept {
		t.last = append(t.last, m)
	}
	for s := range t.subs {
		s.put(m)
	}
}
