package web

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"
)

const kindList = "list"

func recvPush(t *testing.T, s *pushSub) []pushMsg {
	t.Helper()
	select {
	case <-s.ready:
		return s.take()
	case <-time.After(2 * time.Second):
		t.Fatal("no push came")
		return nil
	}
}

func TestPushBusStartsOneProducerPerTopicAndStopsItWithTheLastSub(t *testing.T) {
	t.Parallel()
	var b pushBus
	var started, stopped atomic.Int32
	start := func(ctx context.Context, pub func(pushMsg)) {
		started.Add(1)
		pub(pushMsg{Kind: "k", Data: json.RawMessage(`1`)})
		<-ctx.Done()
		stopped.Add(1)
	}
	a, b1 := newPushSub(), newPushSub()
	leaveA := b.join("t", a, start)
	leaveB := b.join("t", b1, start)
	if got := recvPush(t, a); len(got) != 1 || string(got[0].Data) != "1" {
		t.Fatalf("a got %v", got)
	}
	// The second sub gets the topic's last message too, without a second producer.
	if got := recvPush(t, b1); len(got) != 1 || string(got[0].Data) != "1" {
		t.Fatalf("b got %v", got)
	}
	if n := started.Load(); n != 1 {
		t.Fatalf("%d producers started, want 1", n)
	}
	leaveA()
	time.Sleep(20 * time.Millisecond)
	if stopped.Load() != 0 {
		t.Fatal("producer stopped while a sub was left")
	}
	leaveB()
	deadline := time.Now().Add(2 * time.Second)
	for stopped.Load() != 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if stopped.Load() != 1 {
		t.Fatal("producer did not stop with the last sub")
	}
}

func TestPushBusKeepsOnlyTheNewestMessageOfAKindWhileTheStreamIsBusy(t *testing.T) {
	t.Parallel()
	var b pushBus
	pubc := make(chan func(pushMsg), 1)
	s := newPushSub()
	leave := b.join("t", s, func(ctx context.Context, pub func(pushMsg)) {
		pubc <- pub
		<-ctx.Done()
	})
	defer leave()
	pub := <-pubc
	for i := range 5 {
		pub(pushMsg{Kind: kindList, Data: json.RawMessage{byte('0' + i)}})
	}
	pub(pushMsg{Kind: "other", Data: json.RawMessage(`9`)})
	got := recvPush(t, s)
	if len(got) != 2 || string(got[0].Data) != "4" || got[0].Kind != kindList || string(got[1].Data) != "9" {
		t.Fatalf("got %+v, want the newest list then other", got)
	}
}

func TestPushBusTopicsAreSeparate(t *testing.T) {
	t.Parallel()
	var b pushBus
	x, y := newPushSub(), newPushSub()
	defer b.join("user-a", x, func(ctx context.Context, pub func(pushMsg)) {
		pub(pushMsg{Kind: kindList, Data: json.RawMessage(`"a"`)})
		<-ctx.Done()
	})()
	defer b.join("user-b", y, func(ctx context.Context, _ func(pushMsg)) { <-ctx.Done() })()
	if got := recvPush(t, x); string(got[0].Data) != `"a"` {
		t.Fatalf("x got %v", got)
	}
	select {
	case <-y.ready:
		t.Fatalf("user-b got user-a's push: %v", y.take())
	case <-time.After(50 * time.Millisecond):
	}
}
