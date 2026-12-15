package web_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

// fakeRelay is a Relay of one process: Publish records, Inject plays a
// message of another replica.
type fakeRelay struct {
	mu    sync.Mutex
	sent  [][]byte
	fn    chan func([]byte)
	first chan struct{}
}

func newFakeRelay() *fakeRelay {
	return &fakeRelay{fn: make(chan func([]byte), 1), first: make(chan struct{})}
}

func (f *fakeRelay) Publish(_ context.Context, msg []byte) error {
	f.mu.Lock()
	f.sent = append(f.sent, msg)
	if len(f.sent) == 1 {
		close(f.first)
	}
	f.mu.Unlock()
	return nil
}

func (f *fakeRelay) Listen(ctx context.Context, fn func([]byte), _ func(error)) {
	f.fn <- fn
	<-ctx.Done()
}

func (f *fakeRelay) published() [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]byte(nil), f.sent...)
}

func readEnv(t *testing.T, relay *fakeRelay) *hubEnv {
	t.Helper()
	e := setupWith(t, func(_ *config.Config, o *web.Options, _ *store.Store) {
		if relay != nil {
			o.Relay = relay
		}
	})
	e.gw.AddSession(&gatewaytest.Session{ID: "s2", Title: titleSecond, Live: true, StartedAt: 50, Messages: []map[string]any{
		{kRole: roleUser, keyText: "q1"}, {kRole: roleAssistant, keyText: "a1"}}})
	return e
}

func TestReadChangedReachesTheUsersOtherStream(t *testing.T) {
	t.Parallel()
	e := readEnv(t, nil)
	c := client(t)
	m := login(t, e, c)
	r, stop := stream(t, c, e.url+"/api/stream", "")
	defer stop()
	nextPageEvent(t, r, "hello")
	k := rowKey(roleAssistant, "a1", 2)
	if s := putRead(t, c, e.url+"/api/sessions/pc/s2/read", m.CSRF, map[string]string{fieldKey: k, "client_id": "tab-9"}, nil); s != http.StatusOK {
		t.Fatalf("put = %d", s)
	}
	ev := nextPageEvent(t, r, "read.changed")
	var got readJSON
	if err := json.Unmarshal(ev.Data, &got); err != nil || got.Key != k || got.SessionID != "s2" || got.BackendID != "pc" || got.ClientID != "tab-9" {
		t.Fatalf("read.changed = %s %v", ev.Data, err)
	}
}

func TestReadChangedIsNotSentToAnotherUser(t *testing.T) {
	t.Parallel()
	e := readEnv(t, nil)
	e.is.as("sub-bob", userBob, "family")
	alice, bob := client(t), client(t)
	am := login(t, e, alice)
	login(t, e, bob)
	r, stop := stream(t, bob, e.url+"/api/stream", "")
	defer stop()
	nextPageEvent(t, r, "hello")
	_ = putRead(t, alice, e.url+"/api/sessions/pc/s2/read", am.CSRF, map[string]string{fieldKey: rowKey(roleAssistant, "a1", 2)}, nil)
	_ = putRead(t, alice, e.url+"/api/sessions/pc/s2/read", am.CSRF, map[string]any{fieldUnread: true}, nil)
	if ev, ok := anyEventWithin(r, "read.changed", 700*time.Millisecond); ok {
		t.Fatalf("bob got alice's %s", ev.Data)
	}
}

// anyEventWithin reports an event of kind that arrives within d.
func anyEventWithin(r *bufio.Reader, kind string, d time.Duration) (pageEvent, bool) {
	got := make(chan pageEvent, 1)
	go func() {
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			v, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), "data: ")
			var ev pageEvent
			if ok && json.Unmarshal([]byte(v), &ev) == nil && ev.Kind == kind {
				got <- ev
				return
			}
		}
	}()
	select {
	case ev := <-got:
		return ev, true
	case <-time.After(d):
		return pageEvent{}, false
	}
}

func TestReadChangedCrossesReplicas(t *testing.T) {
	t.Parallel()
	relay := newFakeRelay()
	e := readEnv(t, relay)
	c := client(t)
	m := login(t, e, c)
	r, stop := stream(t, c, e.url+"/api/stream", "")
	defer stop()
	nextPageEvent(t, r, "hello")
	inject := <-relay.fn
	foreign := `{"o":"other-replica","rd":{"user":"` + userAlice + `","state":{"backend_id":"pc","session_id":"s2","key":"2.abc","client_id":"far-tab"}}}`
	inject([]byte(foreign))
	ev := nextPageEvent(t, r, "read.changed")
	var got readJSON
	if err := json.Unmarshal(ev.Data, &got); err != nil || got.Key != "2.abc" || got.ClientID != "far-tab" {
		t.Fatalf("relayed = %s %v", ev.Data, err)
	}
	// An event of another user's is dropped.
	inject([]byte(`{"o":"other-replica","rd":{"user":"someone-else","state":{"backend_id":"pc","session_id":"s2","key":"9.zzz"}}}`))
	// A local change is published for the other replicas, once.
	if s := putRead(t, c, e.url+"/api/sessions/pc/s2/read", m.CSRF, map[string]string{fieldKey: rowKey(roleAssistant, "a1", 2)}, nil); s != http.StatusOK {
		t.Fatalf("put = %d", s)
	}
	// Publishing runs asynchronously, independently of the HTTP response.
	select {
	case <-relay.first:
	case <-time.After(3 * time.Second):
		t.Fatal("no read change published")
	}
	if n := len(relay.published()); n != 1 {
		t.Fatalf("published %d messages, want 1", n)
	}
	// Our own message coming back does not make a second event.
	inject(relay.published()[0])
}
