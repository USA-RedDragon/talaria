package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// storedLists counts the stored-picker session.list calls the gateway got:
// one per read of the chat list (each read sends the stored and live trio).
func storedLists(gw *gatewaytest.Gateway) int {
	n := 0
	for _, c := range gw.Calls() {
		if c.Method != "session.list" || c.Params["scope"] != "stored" {
			continue
		}
		if _, ids := c.Params["session_ids"]; ids {
			continue
		}
		n++
	}
	return n
}

// However many pages, tabs and devices ask for the chat list, the hub reads
// it from Hermes at most once per Options.ListMinGap, and while nothing
// changed only once per Options.ListRefreshEvery: one shared read per
// backend, not one per asker.
func TestChatListReadsAreSharedAndSpaced(t *testing.T) {
	t.Parallel()
	gap := 400 * time.Millisecond
	e := setup(t, service.Options{ListMinGap: gap, ListRefreshEvery: time.Hour})
	ctx := hub.WithCached(context.Background())
	if _, err := e.svc.Sessions(ctx, userAlice); err != nil {
		t.Fatal(err)
	}
	before := storedLists(e.gw)
	stop := time.Now().Add(1200 * time.Millisecond)
	for time.Now().Before(stop) {
		if _, err := e.svc.Sessions(ctx, userAlice); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := storedLists(e.gw) - before; n != 0 {
		t.Fatalf("an unchanged list was read %d more times from Hermes for 120 asks", n)
	}
}

// A chat's turn or title (a gateway event the hub hears) marks the list out
// of date: the next ask is answered from the kept list at once, and the list
// is read again behind it, no sooner than ListMinGap after the last read,
// however many events and asks come meanwhile.
func TestATouchedChatListIsReadAgainAtMostOncePerGap(t *testing.T) {
	t.Parallel()
	gap := 300 * time.Millisecond
	e := setup(t, service.Options{ListMinGap: gap, ListRefreshEvery: time.Hour})
	ctx := hub.WithCached(context.Background())
	ch, stopAttach, err := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stopAttach()
	go func() {
		for range ch {
		}
	}()
	if _, err := e.svc.Sessions(ctx, userAlice); err != nil {
		t.Fatal(err)
	}
	before := storedLists(e.gw)
	e.gw.AddSession(&gatewaytest.Session{ID: "fresh", Title: "Fresh", Live: true, StartedAt: 9000})
	run := 1500 * time.Millisecond
	stop := time.Now().Add(run)
	for time.Now().Before(stop) {
		e.gw.Publish(sLive, "session.updated", map[string]any{})
		time.Sleep(5 * time.Millisecond)
		started := time.Now()
		if _, err := e.svc.Sessions(ctx, userAlice); err != nil {
			t.Fatal(err)
		}
		if d := time.Since(started); d > 200*time.Millisecond {
			t.Fatalf("an ask after a touch waited %s for Hermes", d)
		}
	}
	n := storedLists(e.gw) - before
	if most := int(run/gap) + 2; n > most {
		t.Fatalf("a touched list was read %d times in %s; at most %d with a %s gap", n, run, most, gap)
	}
	if n == 0 {
		t.Fatal("a touched list was never read again")
	}
	if !listed(ctx, t, e.svc, "fresh") {
		t.Fatal("the read behind the answers did not bring the new chat")
	}
}
