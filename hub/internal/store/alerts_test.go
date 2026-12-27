package store_test

import (
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/store"
)

func TestAlertOwnership(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := t.Context()
		chat := store.AlertChat{Owner: "one", Backend: "primary", Session: "example"}
		sub, err := s.SubscribeAlerts(ctx, chat, store.AlertSubscription{Matchers: "{}", Delivery: store.AlertWake})
		if err != nil || sub.ID == "" {
			t.Fatalf("subscribe: %+v %v", sub, err)
		}
		for _, other := range []store.AlertChat{{Owner: "two", Backend: chat.Backend, Session: chat.Session}, {Owner: chat.Owner, Backend: "secondary", Session: chat.Session}, {Owner: chat.Owner, Backend: chat.Backend, Session: "unrelated-chat"}} {
			if got, err := s.AlertSubscriptions(ctx, other); err != nil || len(got) != 0 {
				t.Fatalf("leaked: %+v %v", got, err)
			}
			if ok, err := s.UnsubscribeAlerts(ctx, other, sub.ID); err != nil || ok {
				t.Fatalf("foreign delete: %v %v", ok, err)
			}
		}
		if got, err := s.AlertSubscriptions(ctx, chat); err != nil || len(got) != 1 || got[0] != sub {
			t.Fatalf("list: %+v %v", got, err)
		}
		if ok, err := s.UnsubscribeAlerts(ctx, chat, sub.ID); err != nil || !ok {
			t.Fatalf("delete: %v %v", ok, err)
		}
	})
}

func TestAlertMerge(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := t.Context()
		now := time.Unix(1800000000, 0)
		s.SetClock(func() time.Time { return now })
		chat := store.AlertChat{Owner: "one", Backend: "primary", Session: "example"}
		sub, err := s.SubscribeAlerts(ctx, chat, store.AlertSubscription{Delivery: store.AlertWake})
		if err != nil {
			t.Fatal(err)
		}
		enqueue := func(key string, want int) {
			t.Helper()
			n, err := s.EnqueueAlerts(ctx, []store.AlertEvent{{Subscription: sub.ID, Key: key, Payload: key}})
			if err != nil || n != want {
				t.Fatalf("enqueue: %d %v", n, err)
			}
		}
		enqueue("firing", 1)
		now = now.Add(59 * time.Second)
		enqueue("firing", 0)
		enqueue("resolved", 1)
		if _, ok, err := s.ClaimAlerts(ctx); err != nil || ok {
			t.Fatalf("early claim: %v %v", ok, err)
		}
		now = now.Add(time.Second)
		enqueue("next", 1)
		b, ok, err := s.ClaimAlerts(ctx)
		if err != nil || !ok || len(b.Payloads) != 2 || b.Chat != chat || b.Mode != store.AlertWake {
			t.Fatalf("claim: %+v %v", b, err)
		}
		if _, ok, err := s.ClaimAlerts(ctx); err != nil || ok {
			t.Fatalf("double claim: %v %v", ok, err)
		}
		if err := s.CompleteAlerts(ctx, b.ID); err != nil {
			t.Fatal(err)
		}
		enqueue("firing", 0)
		now = now.Add(time.Minute)
		if b, ok, err := s.ClaimAlerts(ctx); err != nil || !ok || len(b.Payloads) != 1 || b.Payloads[0] != "next" {
			t.Fatalf("next: %+v %v", b, err)
		}
	})
}
