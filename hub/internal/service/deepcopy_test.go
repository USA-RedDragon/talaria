package service_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

const oldChat = "old-chat"

// deepEnv is a backend with more chats than the newest page holds, plus one
// old chat that only a deep read finds.
func deepEnv(t *testing.T, opts service.Options) *env {
	t.Helper()
	e := setup(t, opts)
	e.gw.SetNoSessionIDs(true) // the deep read is how a Hermes without the id lookup is asked
	now := float64(time.Now().Unix())
	for i := range 260 {
		e.gw.AddSession(&gatewaytest.Session{ID: fmt.Sprintf("n%03d", i), Title: fmt.Sprintf("Newer %d", i), Live: true,
			StartedAt: now - 3600 - float64(i*60), LastActiveAt: now - float64(i*60)})
	}
	e.gw.AddSession(&gatewaytest.Session{ID: oldChat, Title: oldChat, Live: true, StartedAt: 100, LastActiveAt: 100})
	return e
}

// listCalls counts the session.list calls that ask for more than 1000 rows (the deep read) and the ones
// that name session_ids (the id lookup).
func listCalls(e *env) (deep, byID int) {
	for _, c := range e.gw.Calls() {
		if c.Method != gateway.MethodSessionList {
			continue
		}
		if lim, _ := c.Params["limit"].(float64); lim > 1000 {
			deep++
		}
		if _, ok := c.Params["session_ids"]; ok {
			byID++
		}
	}
	return deep, byID
}

func find(ctx context.Context, svc *service.Service) ([]hub.Session, error) {
	return svc.FindSessions(ctx, userAlice, []hub.SessionRef{{BackendID: backendPC, SessionID: oldChat}})
}

// A pinned chat past the newest page is found by a deep read of Hermes. When
// Hermes cannot answer that read (it is busy, or refuses a list that long),
// the hub goes on with the chat as the last deep read had it, and says by the
// error that the read failed, so nothing is taken for deleted.
func TestFindSessionsFallsBackToTheLastDeepRead(t *testing.T) {
	t.Parallel()
	shared := &views{}
	opts := service.Options{Views: shared, DeepFor: 20 * time.Millisecond, DeepRetry: 20 * time.Millisecond}
	e := deepEnv(t, opts)
	ctx := context.Background()
	got, err := find(ctx, e.svc)
	if err != nil || len(got) != 1 || got[0].ID != oldChat {
		t.Fatalf("deep read = %+v, %v", got, err)
	}
	for i := 0; i < 100 && !shared.has(hub.ViewDeepKey); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if !shared.has(hub.ViewDeepKey) {
		t.Fatal("the hub kept no copy of the deep read")
	}

	e.gw.SetMaxListLimit(200)
	time.Sleep(60 * time.Millisecond)
	got, err = find(ctx, e.svc)
	if err == nil {
		t.Fatal("a failed deep read reported no error, so the caller would take missing chats for deleted")
	}
	if len(got) != 1 || got[0].ID != oldChat || got[0].Title != oldChat {
		t.Fatalf("after the deep read failed, found = %+v, want the chat from the last deep read", got)
	}

	// A replica that restarted has the stored copy.
	other := service.New(e.cfg.Backends, groups{userAlice: {groupAdmins}}, opts)
	t.Cleanup(other.Close)
	got, err = find(ctx, other)
	if err == nil || len(got) != 1 || got[0].ID != oldChat {
		t.Fatalf("restarted replica, deep read failing: found = %+v, %v; want the stored copy and an error", got, err)
	}
}

// A deep read that failed is not repeated for every page that asks: each one
// is a 20000-row read of a Hermes that was too busy to answer the last.
func TestFailedDeepReadIsNotRepeatedAtOnce(t *testing.T) {
	t.Parallel()
	e := deepEnv(t, service.Options{DeepFor: 20 * time.Millisecond, DeepRetry: time.Hour})
	e.gw.SetMaxListLimit(200)
	ctx := context.Background()
	for range 5 {
		if got, err := find(ctx, e.svc); err == nil || len(got) != 0 {
			t.Fatalf("found = %+v, %v; want nothing and an error", got, err)
		}
		time.Sleep(30 * time.Millisecond)
	}
	if n, _ := listCalls(e); n != 1 {
		t.Fatalf("a failing deep read asked Hermes %d times, want 1", n)
	}
}

// The chats the newest page lacks are looked up by id: a Hermes that lists 20000 chats for every sidebar
// refresh stalls, so the hub asks for the few it needs (session_ids) and reads no deep listing.
func TestFindSessionsLooksChatsUpByID(t *testing.T) {
	t.Parallel()
	e := deepEnv(t, service.Options{})
	e.gw.SetNoSessionIDs(false)
	got, err := find(context.Background(), e.svc)
	if err != nil || len(got) != 1 || got[0].ID != oldChat || got[0].Title != oldChat {
		t.Fatalf("lookup = %+v, %v", got, err)
	}
	if deep, byID := listCalls(e); deep != 0 || byID == 0 {
		t.Fatalf("deep reads %d, lookups by id %d; want no deep read and a lookup by id", deep, byID)
	}
}

// A Hermes from before the id lookup refuses session_ids: the hub reads deep as it did, and does not ask
// the lookup again.
func TestFindSessionsFallsBackToTheDeepReadWithoutTheIDLookup(t *testing.T) {
	t.Parallel()
	// ListFast is how long a caller with an older read waits for a new one before it takes the older
	// and an error saying so (that is the test above); an hour keeps a loaded machine from ending the wait.
	e := deepEnv(t, service.Options{DeepFor: 10 * time.Millisecond, ListFast: time.Hour})
	for range 3 {
		got, err := find(context.Background(), e.svc)
		if err != nil || len(got) != 1 || got[0].ID != oldChat {
			t.Fatalf("fallback = %+v, %v", got, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if deep, byID := listCalls(e); deep == 0 || byID != 1 {
		t.Fatalf("deep reads %d, lookups by id %d; want a deep read and one refused lookup", deep, byID)
	}
}

// When the id lookup fails after it worked, the chats come from the last lookup (memory, or the store on a
// restarted replica) with an error so none is taken for deleted, and the failed lookup is not repeated at once.
func TestIDLookupFailureKeepsTheLastFound(t *testing.T) {
	t.Parallel()
	shared := &views{}
	opts := service.Options{Views: shared, DeepFor: 20 * time.Millisecond, DeepRetry: time.Hour}
	e := deepEnv(t, opts)
	e.gw.SetNoSessionIDs(false)
	ctx := context.Background()
	if got, err := find(ctx, e.svc); err != nil || len(got) != 1 {
		t.Fatalf("lookup = %+v, %v", got, err)
	}
	for i := 0; i < 100 && !shared.has(hub.ViewOlderKey); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if !shared.has(hub.ViewOlderKey) {
		t.Fatal("the hub kept no copy of the chats it looked up")
	}
	e.gw.FailIDLookup("internal_error")
	for range 4 {
		time.Sleep(30 * time.Millisecond)
		got, err := find(ctx, e.svc)
		if err == nil || len(got) != 1 || got[0].ID != oldChat {
			t.Fatalf("lookup failing: found = %+v, %v; want the last found and an error", got, err)
		}
	}
	if _, byID := listCalls(e); byID != 2 {
		t.Fatalf("%d lookups by id, want 2 (the one that worked, one that failed)", byID)
	}
	other := service.New(e.cfg.Backends, groups{userAlice: {groupAdmins}}, opts)
	t.Cleanup(other.Close)
	got, err := find(ctx, other)
	if err == nil || len(got) != 1 || got[0].ID != oldChat {
		t.Fatalf("restarted replica: found = %+v, %v; want the stored copy and an error", got, err)
	}
}

// A caller that gives up (the page's request is canceled) must not leave a
// failed read behind: the next caller finds the chat with no error, and the
// read that the canceled one started went on and was kept.
func TestCanceledFindDoesNotPoisonTheNextOne(t *testing.T) {
	t.Parallel()
	for _, byID := range []bool{true, false} {
		e := deepEnv(t, service.Options{DeepFor: 20 * time.Millisecond, DeepRetry: time.Hour})
		e.gw.SetNoSessionIDs(!byID)
		release := e.gw.Silence()
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
		got, err := find(ctx, e.svc)
		cancel()
		if len(got) != 0 || err == nil {
			t.Fatalf("byID %v: a canceled find = %+v, %v; want nothing and an error", byID, got, err)
		}
		release()
		var last error
		for range 100 {
			if got, last = find(context.Background(), e.svc); last == nil && len(got) == 1 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if last != nil || len(got) != 1 || got[0].ID != oldChat {
			t.Fatalf("byID %v: the find after a canceled one = %+v, %v; want the chat and no error", byID, got, last)
		}
	}
}

// With the last good lookup in hand, a find never waits long on a Hermes
// that stopped answering: it gets the chats at once.
func TestFindServesTheLastLookupWhileHermesIsSilent(t *testing.T) {
	t.Parallel()
	e := deepEnv(t, service.Options{DeepFor: 20 * time.Millisecond, DeepRetry: 20 * time.Millisecond, ListFast: 50 * time.Millisecond})
	e.gw.SetNoSessionIDs(false)
	if got, err := find(context.Background(), e.svc); err != nil || len(got) != 1 {
		t.Fatalf("lookup = %+v, %v", got, err)
	}
	release := e.gw.Silence()
	defer release()
	for range 3 {
		time.Sleep(30 * time.Millisecond)
		start := time.Now()
		got, _ := find(context.Background(), e.svc)
		if len(got) != 1 || got[0].ID != oldChat || time.Since(start) > 2*time.Second {
			t.Fatalf("silent Hermes: found = %+v after %v; want the last found quickly", got, time.Since(start))
		}
	}
}

// A caller that waited for a deep read gets that read, even when it has aged
// past DeepFor by the time the caller runs again (a loaded machine): it is
// not told to take an older copy, and does not start another read.
func TestFindSessionsTakesTheDeepReadItWaitedFor(t *testing.T) {
	t.Parallel()
	e := deepEnv(t, service.Options{DeepFor: time.Nanosecond})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	got, err := find(ctx, e.svc)
	if err != nil || len(got) != 1 || got[0].ID != oldChat {
		t.Fatalf("deep read = %+v, %v", got, err)
	}
	// One deep read is three session.list calls (stored, live with hidden, live).
	if deep, _ := listCalls(e); deep != 3 {
		t.Fatalf("the caller's read was thrown away: %d deep list calls, want 3 (one read)", deep)
	}
}

// Agents list and message every chat, not only the newest page: an old
// pinned chat past the 200 newest rows (cron runs fill that page) is in
// SessionsOf.
func TestSessionsOfReachesChatsPastTheNewestPage(t *testing.T) {
	t.Parallel()
	e := deepEnv(t, service.Options{})
	list, err := e.svc.SessionsOf(context.Background(), backendPC)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, s := range list {
		seen[s.ID]++
	}
	if seen[oldChat] != 1 || seen["n000"] != 1 || seen["n259"] != 1 {
		t.Fatalf("old %d, n000 %d, n259 %d of %d chats", seen[oldChat], seen["n000"], seen["n259"], len(list))
	}
}
