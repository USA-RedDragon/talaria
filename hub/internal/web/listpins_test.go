package web_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// Hermes lists only the newest chats of a backend. A pinned chat older than
// that page must still be in the list, and so must a chat the page asks for
// by name (the one it has open, as when a search result opens an old chat).
func TestListHoldsPinnedAndAskedChatsOlderThanTheListedPage(t *testing.T) {
	t.Parallel()
	e := setup(t)
	now := float64(time.Now().Unix())
	for i := range 260 {
		e.gw.AddSession(&gatewaytest.Session{ID: fmt.Sprintf("n%03d", i), Title: fmt.Sprintf("Newer %d", i), Live: true,
			StartedAt: now - 3600 - float64(i*60), LastActiveAt: now - float64(i*60)})
	}
	for _, id := range []string{"old-pin", "old-plain"} {
		e.gw.AddSession(&gatewaytest.Session{ID: id, Title: id, Live: true, StartedAt: 100, LastActiveAt: 100})
	}
	c := client(t)
	m := login(t, e, c)
	if s := apiJSON(t, c, http.MethodPost, e.url+"/api/sessions/pc/old-pin/pin", m.CSRF, map[string]bool{keyPinned: true}, nil); s != http.StatusNoContent {
		t.Fatalf("pin = %d", s)
	}
	got := listed(t, e, c)
	if p, ok := got["old-pin"]; !ok || !p.Pinned {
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
	if !seen["old-plain"] || !seen["old-pin"] || seen["missing"] {
		t.Fatalf("list with an asked chat: old-plain %v, old-pin %v, missing %v", seen["old-plain"], seen["old-pin"], seen["missing"])
	}
}
