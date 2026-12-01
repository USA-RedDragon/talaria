package web_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

// Hermes lists only the newest chats of a backend. A pinned chat older than
// that page must still be in the list, and so must a chat the page asks for
// by name (the one it has open, as when a search result opens an old chat).
// oldPin is a chat older than the newest page.
const oldPin = "old-pin"

func TestListHoldsPinnedAndAskedChatsOlderThanTheListedPage(t *testing.T) {
	t.Parallel()
	e := setup(t)
	now := float64(time.Now().Unix())
	for i := range 260 {
		e.gw.AddSession(&gatewaytest.Session{ID: fmt.Sprintf("n%03d", i), Title: fmt.Sprintf("Newer %d", i), Live: true,
			StartedAt: now - 3600 - float64(i*60), LastActiveAt: now - float64(i*60)})
	}
	for _, id := range []string{oldPin, "old-plain"} {
		e.gw.AddSession(&gatewaytest.Session{ID: id, Title: id, Live: true, StartedAt: 100, LastActiveAt: 100})
	}
	c := client(t)
	m := login(t, e, c)
	if s := apiJSON(t, c, http.MethodPost, e.url+"/api/sessions/pc/"+oldPin+"/pin", m.CSRF, map[string]bool{keyPinned: true}, nil); s != http.StatusNoContent {
		t.Fatalf("pin = %d", s)
	}
	got := listed(t, e, c)
	if p, ok := got[oldPin]; !ok || !p.Pinned {
		t.Fatalf("the pinned chat older than the listed page is %+v, want listed and pinned", p)
	}
	if _, ok := got["old-plain"]; ok {
		t.Fatalf("an old chat nobody pinned or asked for is in the list")
	}
	var asked []listedJSON
	if s := apiJSON(t, c, http.MethodGet, e.url+"/api/sessions?also=pc/old-plain&also=pc/missing", "", nil, &asked); s != http.StatusOK {
		t.Fatalf("sessions also = %d", s)
	}
	seen := map[string]bool{}
	for _, x := range asked {
		seen[x.ID] = true
	}
	if !seen["old-plain"] || !seen[oldPin] || seen["missing"] {
		t.Fatalf("list with an asked chat: old-plain %v, old-pin %v, missing %v", seen["old-plain"], seen[oldPin], seen["missing"])
	}
}

// A Hermes from before patch 0216 refuses a session.list of more than 200
// rows, so the hub cannot read the chats past its newest page. Pins must
// survive that: they are not dropped as if the chats were deleted, however
// long the read fails.
func TestPinsOfChatsPastTheListedPageSurviveAHermesThatCapsTheList(t *testing.T) {
	t.Parallel()
	e := setupWith(t, func(_ *config.Config, o *web.Options, _ *store.Store) { o.MarksKeep = 100 * time.Millisecond })
	e.gw.SetMaxListLimit(200)
	now := float64(time.Now().Unix())
	for i := range 260 {
		e.gw.AddSession(&gatewaytest.Session{ID: fmt.Sprintf("n%03d", i), Title: fmt.Sprintf("Newer %d", i), Live: true,
			StartedAt: now - 3600 - float64(i*60), LastActiveAt: now - float64(i*60)})
	}
	e.gw.AddSession(&gatewaytest.Session{ID: oldPin, Title: oldPin, Live: true, StartedAt: 100, LastActiveAt: 100})
	c := client(t)
	m := login(t, e, c)
	if s := apiJSON(t, c, http.MethodPost, e.url+"/api/sessions/pc/"+oldPin+"/pin", m.CSRF, map[string]bool{keyPinned: true}, nil); s != http.StatusNoContent {
		t.Fatalf("pin = %d", s)
	}
	for range 3 {
		listed(t, e, c)
		time.Sleep(150 * time.Millisecond)
	}
	marks, _, err := e.store.ChatMarks(context.Background(), userAlice)
	if err != nil {
		t.Fatal(err)
	}
	if !marks[hub.SessionRef{BackendID: "pc", SessionID: oldPin}].Pinned {
		t.Fatalf("the pin of a chat past the listed page was dropped while Hermes refused the deep read: %+v", marks)
	}
}

// With a Hermes that reads the whole history, a pinned chat past the newest
// page is listed pinned for every device, again after a reload, and stays
// pinned in the store.
func TestPinnedOldChatIsListedPinnedOnEveryRead(t *testing.T) {
	t.Parallel()
	e := setup(t)
	now := float64(time.Now().Unix())
	for i := range 420 {
		e.gw.AddSession(&gatewaytest.Session{ID: fmt.Sprintf("n%03d", i), Title: fmt.Sprintf("Newer %d", i), Live: true,
			StartedAt: now - 3600 - float64(i*60), LastActiveAt: now - float64(i*60)})
	}
	e.gw.AddSession(&gatewaytest.Session{ID: oldPin, Title: oldPin, Live: true, StartedAt: 100, LastActiveAt: 100})
	phone, laptop := client(t), client(t)
	m := login(t, e, phone)
	login(t, e, laptop)
	if s := apiJSON(t, phone, http.MethodPost, e.url+"/api/sessions/pc/"+oldPin+"/pin", m.CSRF, map[string]bool{keyPinned: true}, nil); s != http.StatusNoContent {
		t.Fatalf("pin = %d", s)
	}
	for i, c := range []*http.Client{phone, laptop, phone, laptop} {
		if p := listed(t, e, c)[oldPin]; !p.Pinned {
			t.Fatalf("read %d: the pinned chat past the 200 newest is %+v, want listed and pinned", i, p)
		}
	}
}
