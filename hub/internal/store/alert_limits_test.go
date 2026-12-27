package store_test

import (
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/store"
)

func TestAlertWakeCapAndRetry(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := t.Context()
		now := time.Unix(1800000000, 0)
		s.SetClock(func() time.Time { return now })
		chat := store.AlertChat{Owner: "subscriber", Backend: "sample", Session: "limited-chat"}
		for i := 0; i <= store.AlertWakeLimit; i++ {
			sub, err := s.SubscribeAlerts(ctx, chat, store.AlertSubscription{Delivery: store.AlertWake})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.EnqueueAlerts(ctx, []store.AlertEvent{{Subscription: sub.ID, Key: "example-event", Payload: "event"}}); err != nil {
				t.Fatal(err)
			}
		}
		now = now.Add(store.AlertMergeWindow)
		for i := 0; i <= store.AlertWakeLimit; i++ {
			batch, ok, err := s.ClaimAlerts(ctx)
			if err != nil || !ok || (batch.Mode == store.AlertWake) != (i < store.AlertWakeLimit) {
				t.Fatalf("claim %d: %+v %v", i, batch, err)
			}
			if i == store.AlertWakeLimit {
				now = now.Add(time.Minute)
				retry, ok, err := s.ClaimAlerts(ctx)
				if err != nil || !ok || retry.ID != batch.ID || retry.Mode != store.AlertQueue {
					t.Fatalf("retry: %+v %v", retry, err)
				}
			}
			if err = s.CompleteAlerts(ctx, batch.ID); err != nil {
				t.Fatal(err)
			}
		}
	})
}
