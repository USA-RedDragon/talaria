package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

func carriedSession(t *testing.T, tk *takeover) (hub.Session, bool) {
	t.Helper()
	ss, err := tk.svc.Sessions(hub.WithCached(context.Background()), userAlice)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range ss {
		if s.ID == sCarried {
			return s, true
		}
	}
	return hub.Session{}, false
}

func takeoverHandedOver(t *testing.T) *takeover {
	t.Helper()
	tk := newTakeover(t)
	tk.old.PushLists()
	tk.next.PushLists()
	waitFor(t, "the chat to show running", func() bool { s, _ := carriedSession(t, tk); return s.Running })
	waitFor(t, "the hub to see the push capability", func() bool { return tk.svc.ListPushed(backendPC) })
	// A turn runs in the old gateway when it hands over.
	ch, stop, err := tk.svc.Attach(context.Background(), userAlice, backendPC, sCarried, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	next(t, ch)
	tk.old.HandOver(tk.next, true)
	deadline := time.Now().Add(5 * time.Second)
	for tk.next.ConnCount() == 0 || tk.old.ConnCount() != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("sockets: old %d, next %d", tk.old.ConnCount(), tk.next.ConnCount())
		}
		time.Sleep(10 * time.Millisecond)
	}
	return tk
}

// After a handover the running set the gateway that took over pushes is the
// one that counts: a chat it says is idle is not running, whatever the old
// gateway last said.
func TestRunningFollowsTheGatewayThatTookOver(t *testing.T) {
	t.Parallel()
	tk := takeoverHandedOver(t)
	tk.next.SetRunning(sCarried, false)
	tk.next.SessionsChanged([]string{sCarried})
	waitFor(t, "the chat to show idle after the handover", func() bool {
		s, ok := carriedSession(t, tk)
		return ok && !s.Running
	})
}

// A whole read after a handover also clears a stale running flag.
func TestListReadAfterHandoverClearsRunning(t *testing.T) {
	t.Parallel()
	tk := takeoverHandedOver(t)
	tk.next.SetRunning(sCarried, false)
	// No push at all: the chat list is read again.
	if _, err := tk.svc.Sessions(context.Background(), userAlice); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the chat to show idle after a list read", func() bool {
		s, ok := carriedSession(t, tk)
		return ok && !s.Running
	})
}

// Cached list reads and turn ends run at once without sharing the kept list's
// elements; go test -race fails here when a reader copies them unlocked.
func TestKeptListReadsDuringTurnEnds(t *testing.T) {
	t.Parallel()
	tk := takeoverHandedOver(t)
	waitFor(t, "the list to be read from the gateway that took over", func() bool {
		s, ok := carriedSession(t, tk)
		return ok && s.Running
	})
	done := make(chan struct{})
	read := make(chan struct{})
	go func() {
		defer close(read)
		for {
			select {
			case <-done:
				return
			default:
			}
			if _, err := tk.svc.Sessions(hub.WithCached(context.Background()), userAlice); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	for range 200 {
		tk.next.Publish(sCarried, hub.KindMessageComplete, map[string]any{kText: "ended"})
	}
	waitFor(t, "the chat to show idle at the turn's end", func() bool {
		s, ok := carriedSession(t, tk)
		return ok && !s.Running
	})
	close(done)
	<-read
}

// A turn that ends, as the gateway streams it, ends the chat's running flag at
// once, from the gateway that took over as from the one before.
func TestTurnEndClearsRunningWithoutAPush(t *testing.T) {
	t.Parallel()
	tk := takeoverHandedOver(t)
	waitFor(t, "the list to be read from the gateway that took over", func() bool {
		s, ok := carriedSession(t, tk)
		return ok && s.Running
	})
	tk.next.SetRunning(sCarried, false)
	tk.next.Publish(sCarried, hub.KindMessageComplete, map[string]any{kText: "ended"})
	waitFor(t, "the chat to show idle at the turn's end", func() bool {
		s, ok := carriedSession(t, tk)
		return ok && !s.Running
	})
}
