package service_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// A hub that starts with the store's copy of the older chats and then looks
// pinned chats up by id must not panic: the copy fills olderFound before the
// first lookup has made olderAsked (v0.26.164 died on "assignment to entry
// in nil map" in readOlder right after the gateways opened).
func TestFirstIDLookupAfterRestartWithStoredCopy(t *testing.T) {
	t.Parallel()
	shared := &views{}
	stored, err := json.Marshal([]hub.Session{{ID: "gone-chat", Title: "from the store"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := shared.SaveView(context.Background(), backendPC, hub.ViewOlderKey, stored, time.Now()); err != nil {
		t.Fatal(err)
	}
	e := deepEnv(t, service.Options{Views: shared, DeepFor: time.Minute, DeepRetry: time.Hour})
	e.gw.SetNoSessionIDs(false)
	got, err := find(context.Background(), e.svc)
	if err != nil || len(got) != 1 || got[0].ID != oldChat {
		t.Fatalf("first lookup after a restart = %+v, %v; want the chat and no error", got, err)
	}
	// A second pass over ids the store's copy held asks again, still without a panic.
	refs := []hub.SessionRef{{BackendID: backendPC, SessionID: oldChat}, {BackendID: backendPC, SessionID: "gone-chat"}}
	if _, err := e.svc.FindSessions(context.Background(), userAlice, refs); err != nil {
		t.Fatalf("second lookup: %v", err)
	}
}
