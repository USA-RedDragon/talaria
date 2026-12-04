package service_test

import (
	"context"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// pushSetup is setup with backendPC's Hermes pushing list changes, and the hub's first
// list read done so the connection is up and the push is known.
func pushSetup(t *testing.T, opts service.Options) *env {
	t.Helper()
	e := setup(t, opts)
	e.gw.PushLists()
	e.gw2.PushLists()
	ctx := hub.WithCached(context.Background())
	if _, err := e.svc.Sessions(ctx, userAlice); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the hub to see the push capability", func() bool { return e.svc.ListPushed(backendPC) })
	return e
}

const (
	sOldID    = "s-old"
	chatFresh = "fresh"
)

func sessionOf(t *testing.T, svc *service.Service, id string) (hub.Session, bool) {
	t.Helper()
	ss, err := svc.Sessions(hub.WithCached(context.Background()), userAlice)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range ss {
		if s.ID == id {
			return s, true
		}
	}
	return hub.Session{}, false
}

// With a Hermes that pushes changes, an unchanged chat list is not read again for the
// short refresh interval: only the slow resync reads it, however many pages ask.
func TestAPushedChatListIsNotPolled(t *testing.T) {
	t.Parallel()
	e := pushSetup(t, service.Options{ListMinGap: 20 * time.Millisecond, ListRefreshEvery: 20 * time.Millisecond, ListResync: time.Hour})
	before := e.gw.ListCalls()
	stop := time.Now().Add(800 * time.Millisecond)
	for time.Now().Before(stop) {
		sessionOf(t, e.svc, sLive)
		time.Sleep(10 * time.Millisecond)
	}
	after := e.gw.ListCalls()
	for _, k := range []string{"stored", "live", "ids"} {
		if after[k] != before[k] {
			t.Errorf("%s session.list calls went from %d to %d with nothing changed", k, before[k], after[k])
		}
	}
}

// A chat created elsewhere shows as soon as Hermes names it, read by id, not by a
// whole list read.
func TestAChatHermesNamesIsAddedWithoutAWholeRead(t *testing.T) {
	t.Parallel()
	e := pushSetup(t, service.Options{ListResync: time.Hour, ListRefreshEvery: time.Hour})
	before := e.gw.ListCalls()
	e.gw.AddSession(&gatewaytest.Session{ID: chatFresh, Title: "Made elsewhere", StartedAt: 9000,
		Messages: []map[string]any{{keyRole: roleUser, kText: "hi"}}})
	e.gw.SessionsChanged([]string{chatFresh})
	waitFor(t, "the new chat in the list", func() bool { _, ok := sessionOf(t, e.svc, chatFresh); return ok })
	if s, _ := sessionOf(t, e.svc, chatFresh); s.Title != "Made elsewhere" {
		t.Fatalf("title %q", s.Title)
	}
	if after := e.gw.ListCalls(); after["stored"] != before["stored"] {
		t.Fatalf("a whole stored list was read for one new chat: %v -> %v", before, after)
	}
}

// A live chat created elsewhere (not offered by the stored lookup) is found by the
// live list once, then known.
func TestALiveChatHermesNamesIsAdded(t *testing.T) {
	t.Parallel()
	e := pushSetup(t, service.Options{ListResync: time.Hour, ListRefreshEvery: time.Hour})
	e.gw.AddSession(&gatewaytest.Session{ID: "open-new", Title: "Open elsewhere", Live: true, StartedAt: 9100})
	e.gw.SessionsChanged([]string{"open-new"})
	waitFor(t, "the new live chat in the list", func() bool { _, ok := sessionOf(t, e.svc, "open-new"); return ok })
}

// The running set Hermes pushes marks chats running and idle with no read.
func TestPushedRunningSetMarksChats(t *testing.T) {
	t.Parallel()
	e := pushSetup(t, service.Options{ListResync: time.Hour, ListRefreshEvery: time.Hour})
	before := e.gw.ListCalls()
	e.gw.SetRunning(sOldID, true)
	e.gw.SessionsChanged([]string{sOldID})
	waitFor(t, "s-old to show running", func() bool { s, _ := sessionOf(t, e.svc, sOldID); return s.Running })
	e.gw.SetRunning(sOldID, false)
	e.gw.SessionsChanged([]string{sOldID})
	waitFor(t, "s-old to show idle", func() bool { s, _ := sessionOf(t, e.svc, sOldID); return !s.Running })
	if after := e.gw.ListCalls(); after["stored"] != before["stored"] || after["live"] != before["live"] {
		t.Fatalf("running changes read the list: %v -> %v", before, after)
	}
}

// Hermes's pushed running set holds the chats with a turn running; a chat whose only
// work runs in the background (a subagent waiting on an approval) is running in the
// list Hermes reads, and stays running until a push says it changed.
func TestBackgroundRunningOutlivesAPushThatOmitsIt(t *testing.T) {
	t.Parallel()
	e := pushSetup(t, service.Options{ListResync: time.Hour, ListRefreshEvery: time.Hour, ListMinGap: 10 * time.Millisecond})
	e.gw.SetRunning(sOldID, true)
	// Hermes's running set lacks it (no turn runs); a whole read lists it running.
	e.gw.SessionsChangedRunning(nil, []string{})
	waitFor(t, "s-old to show running", func() bool { s, _ := sessionOf(t, e.svc, sOldID); return s.Running })
	e.gw.SessionsChangedRunning([]string{sLive}, []string{})
	time.Sleep(300 * time.Millisecond)
	if s, _ := sessionOf(t, e.svc, sOldID); !s.Running {
		t.Fatal("a push about another chat ended s-old's background run")
	}
	e.gw.SetRunning(sOldID, false)
	e.gw.SessionsChangedRunning([]string{sOldID}, []string{})
	waitFor(t, "s-old to show idle once a push names it", func() bool { s, _ := sessionOf(t, e.svc, sOldID); return !s.Running })
}

// Every pushed change wakes whoever watches the list, so pages hear of it at once.
func TestListWatchersHearPushedChanges(t *testing.T) {
	t.Parallel()
	e := pushSetup(t, service.Options{ListResync: time.Hour, ListRefreshEvery: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := e.svc.WatchList(ctx)
	e.gw.SetRunning(sOldID, true)
	e.gw.SessionsChanged([]string{sOldID})
	select {
	case <-ch:
	case <-time.After(3 * time.Second):
		t.Fatal("no word of the change")
	}
}

// Without the ids (Hermes could not say), the hub reads the list again.
func TestAChangeWithoutIDsReadsTheListAgain(t *testing.T) {
	t.Parallel()
	e := pushSetup(t, service.Options{ListResync: time.Hour, ListRefreshEvery: time.Hour, ListMinGap: 10 * time.Millisecond})
	e.gw.AddSession(&gatewaytest.Session{ID: "unnamed", Title: "Unnamed", StartedAt: 9200,
		Messages: []map[string]any{{keyRole: roleUser, kText: "hi"}}})
	e.gw.SessionsChanged(nil)
	waitFor(t, "the chat after a resync", func() bool { _, ok := sessionOf(t, e.svc, "unnamed"); return ok })
}

// A list read asks Hermes for the live chats once, with their flags, not twice.
func TestAPushingHermesIsListedWithOneLiveCall(t *testing.T) {
	t.Parallel()
	e := pushSetup(t, service.Options{ListResync: time.Hour, ListRefreshEvery: time.Hour, ListMinGap: 10 * time.Millisecond})
	e.gw.AddSession(&gatewaytest.Session{ID: "arch", Title: "Archived", Live: true, Archived: true, StartedAt: 9300})
	before := e.gw.ListCalls()
	e.gw.SessionsChanged(nil)
	waitFor(t, "the archived chat", func() bool { s, ok := sessionOf(t, e.svc, "arch"); return ok && s.Archived })
	after := e.gw.ListCalls()
	if after["live"]-before["live"] != 1 {
		t.Fatalf("live calls %d -> %d, want one more", before["live"], after["live"])
	}
	if s, _ := sessionOf(t, e.svc, sLive); s.Archived {
		t.Fatal("a live chat that is not archived reads archived")
	}
}
