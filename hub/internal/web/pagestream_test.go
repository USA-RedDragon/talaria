package web_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

// pageEvent is one event of the page stream.
type pageEvent struct {
	Kind string          `json:"kind"`
	Data json.RawMessage `json:"data"`
}

// nextPageEvent reads the page stream up to an event of kind within d.
func nextPageEvent(t *testing.T, r *bufio.Reader, kind string) pageEvent {
	t.Helper()
	got := make(chan pageEvent, 1)
	go func() {
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				close(got)
				return
			}
			v, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), "data: ")
			if !ok {
				continue
			}
			var ev pageEvent
			if json.Unmarshal([]byte(v), &ev) == nil && ev.Kind == kind {
				got <- ev
				return
			}
		}
	}()
	select {
	case ev, ok := <-got:
		if !ok {
			t.Fatalf("page stream ended before %s", kind)
		}
		return ev
	case <-time.After(3 * time.Second):
		t.Fatalf("no %s on the page stream within 3s", kind)
	}
	return pageEvent{}
}

func pageEnv(t *testing.T) *hubEnv {
	t.Helper()
	return setupWith(t, func(_ *config.Config, o *web.Options, st *store.Store) {
		o.Version = "v-page-1"
		o.Notices, o.Notifier = st, &fakeNotifier{}
	})
}

// The page stream greets with the hub's release, so an open page learns a new
// release without asking, and carries the chat list.
func TestPageStreamSaysTheReleaseAndCarriesTheList(t *testing.T) {
	t.Parallel()
	e := pageEnv(t)
	c := client(t)
	login(t, e, c)
	r, stop := stream(t, c, e.url+"/api/stream?build=v-old", "")
	defer stop()
	hello := nextPageEvent(t, r, "hello")
	if !strings.Contains(string(hello.Data), `"version":"v-page-1"`) {
		t.Fatalf("hello = %s", hello.Data)
	}
	if l := nextPageEvent(t, r, "sessions.list"); !strings.Contains(string(l.Data), `"s1"`) {
		t.Fatalf("list = %s", l.Data)
	}
}

// A page that has a chat in view is present in it for as long as its stream is
// open, with no request of its own, and not after the stream ends.
func TestPageStreamIsThePresenceHeartbeat(t *testing.T) {
	t.Parallel()
	e := pageEnv(t)
	c := client(t)
	login(t, e, c)
	r, stop := stream(t, c, e.url+"/api/stream?view=pc/s1", "")
	t.Cleanup(stop)
	nextPageEvent(t, r, "hello")
	present := func() bool {
		ok, _ := e.store.Present(context.Background(), userAlice, "pc", "s1", time.Now().Add(-time.Minute))
		return ok
	}
	if !present() {
		t.Fatal("a page with the chat in view is not present in it")
	}
	stop()
	deadline := time.Now().Add(3 * time.Second)
	for present() {
		if time.Now().After(deadline) {
			t.Fatal("presence outlived the stream")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A chat the user may not open is never marked present.
func TestPageStreamRefusesAForeignView(t *testing.T) {
	t.Parallel()
	e := pageEnv(t)
	c := client(t)
	login(t, e, c)
	r, stop := stream(t, c, e.url+"/api/stream?view="+backendHome+"/s1", "")
	defer stop()
	nextPageEvent(t, r, "hello")
	if ok, _ := e.store.Present(context.Background(), userAlice, backendHome, "s1", time.Now().Add(-time.Minute)); ok {
		t.Fatal("presence in a backend the user may not use")
	}
}

// The slow lists arrive on the stream at open and again after the user changes
// one, with no request for them.
func TestPageStreamPushesFeedsAfterAChange(t *testing.T) {
	t.Parallel()
	e := pageEnv(t)
	c := client(t)
	m := login(t, e, c)
	r, stop := stream(t, c, e.url+"/api/stream?feeds=computers,devices", "")
	defer stop()
	nextPageEvent(t, r, "hello")
	nextPageEvent(t, r, "computers")
	if s := apiJSON(t, c, http.MethodPost, e.url+"/api/sessions/pc/s1/pin", m.CSRF, map[string]bool{keyPinned: true}, nil); s != http.StatusNoContent {
		t.Fatalf("pin = %d", s)
	}
	nextPageEvent(t, r, "sessions.list")
}

// A build named in a request header is counted by build, so which code each
// page runs shows in the hub's own numbers.
func TestRequestsAreCountedByBuild(t *testing.T) {
	t.Parallel()
	e := pageEnv(t)
	c := client(t)
	login(t, e, c)
	for i := 0; i < 3; i++ {
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, e.url+"/api/me", nil)
		req.Header.Set("X-Hub-Build", "v-old-android")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
	}
	_, body := get(t, c, e.url+"/api/builds")
	if !strings.Contains(body, `"v-old-android":3`) {
		t.Fatalf("builds = %s", body)
	}
}

// Two tabs on one chat: when one closes, the user is still present in the chat
// for the other (Telegram's "seen in the hub" routing must not miss them).
func TestPageStreamPresenceSurvivesAnotherTabClosing(t *testing.T) {
	t.Parallel()
	e := pageEnv(t)
	c := client(t)
	login(t, e, c)
	r1, stop1 := stream(t, c, e.url+"/api/stream?view=pc/s1", "")
	t.Cleanup(stop1)
	r2, stop2 := stream(t, c, e.url+"/api/stream?view=pc/s1", "")
	t.Cleanup(stop2)
	nextPageEvent(t, r1, "hello")
	nextPageEvent(t, r2, "hello")
	stop1()
	time.Sleep(500 * time.Millisecond)
	if ok, _ := e.store.Present(context.Background(), userAlice, "pc", "s1", time.Now().Add(-time.Minute)); !ok {
		t.Fatal("the user is not present after one of two tabs closed")
	}
	stop2()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if ok, _ := e.store.Present(context.Background(), userAlice, "pc", "s1", time.Now().Add(-time.Minute)); !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("presence outlived both tabs")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
