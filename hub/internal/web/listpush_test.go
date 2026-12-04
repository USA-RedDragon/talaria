package web_test

import (
	"bufio"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

// listPush is a sessions.list push: the whole sidebar as the page draws it.
type listPush struct {
	Backends []struct {
		ID string `json:"id"`
	} `json:"backends"`
	Sessions []listedJSON `json:"sessions"`
	Places   []struct {
		SessionID string `json:"session_id"`
	} `json:"places"`
}

// nextListPush reads a chat stream up to its next sessions.list push.
func nextListPush(t *testing.T, r *bufio.Reader, within time.Duration) listPush {
	t.Helper()
	got := make(chan listPush, 1)
	go func() {
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				close(got)
				return
			}
			d, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), "data: ")
			if !ok {
				continue
			}
			var f struct {
				Kind string   `json:"kind"`
				Data listPush `json:"data"`
			}
			if json.Unmarshal([]byte(d), &f) == nil && f.Kind == "sessions.list" {
				got <- f.Data
				return
			}
		}
	}()
	select {
	case p, ok := <-got:
		if !ok {
			t.Fatal("stream ended before a list push")
		}
		return p
	case <-time.After(within):
		t.Fatalf("no list push within %s", within)
	}
	return listPush{}
}

func pushHub(t *testing.T) *hubEnv {
	t.Helper()
	e := setupService(t, func(_ *config.Config, _ *web.Options, _ *store.Store) {}, func(o *service.Options) {
		o.ListRefreshEvery, o.ListMinGap, o.ListResync = time.Hour, 50*time.Millisecond, time.Hour
	})
	e.gw.PushLists()
	return e
}

// A chat created outside the hub reaches an open page over its chat stream within a
// second, with the whole list, and the page asks for nothing.
func TestAChatMadeElsewhereIsPushedToTheOpenPage(t *testing.T) {
	t.Parallel()
	e := pushHub(t)
	c := client(t)
	login(t, e, c)
	listed(t, e, c)
	r, stop := stream(t, c, e.url+"/api/sessions/pc/s1/events", "")
	defer stop()
	readEvents(t, r, "snapshot")
	time.Sleep(200 * time.Millisecond) // the stream's topic is joined
	e.gw.AddSession(&gatewaytest.Session{ID: chatElsewhere, Title: "From the TUI", Live: true, StartedAt: 9000,
		Messages: []map[string]any{{kRole: roleUser, keyText: "hi"}}})
	e.gw.SessionsChanged([]string{chatElsewhere})
	deadline := time.Now().Add(2 * time.Second)
	for {
		p := nextListPush(t, r, time.Until(deadline))
		for _, x := range p.Sessions {
			if x.ID == chatElsewhere {
				if len(p.Backends) == 0 {
					t.Fatal("the push has no backends")
				}
				return
			}
		}
	}
}

// A pin made in one tab reaches the other tab's stream at once, and the pushed list
// keeps the pin.
func TestAPinIsPushedToOtherTabs(t *testing.T) {
	t.Parallel()
	e := pushHub(t)
	c := client(t)
	m := login(t, e, c)
	listed(t, e, c)
	r, stop := stream(t, c, e.url+"/api/sessions/pc/s1/events", "")
	defer stop()
	readEvents(t, r, "snapshot")
	time.Sleep(200 * time.Millisecond)
	if s := apiJSON(t, c, http.MethodPost, e.url+"/api/sessions/pc/s1/pin", m.CSRF, map[string]bool{keyPinned: true}, nil); s != http.StatusNoContent {
		t.Fatalf("pin = %d", s)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		p := nextListPush(t, r, time.Until(deadline))
		for _, x := range p.Sessions {
			if x.ID == "s1" && x.Pinned {
				return
			}
		}
	}
}

// Nothing changed, nothing is pushed: an idle stream costs Hermes no list reads.
func TestAnIdleStreamReadsNoLists(t *testing.T) {
	t.Parallel()
	e := pushHub(t)
	c := client(t)
	login(t, e, c)
	listed(t, e, c)
	r, stop := stream(t, c, e.url+"/api/sessions/pc/s1/events", "")
	defer stop()
	readEvents(t, r, "snapshot")
	time.Sleep(300 * time.Millisecond)
	before := e.gw.ListCalls()
	time.Sleep(1500 * time.Millisecond)
	after := e.gw.ListCalls()
	for _, k := range []string{"stored", "live", "ids"} {
		if after[k] != before[k] {
			t.Errorf("%s session.list calls %d -> %d on an idle stream", k, before[k], after[k])
		}
	}
}
