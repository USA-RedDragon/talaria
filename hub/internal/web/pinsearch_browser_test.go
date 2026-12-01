package web_test

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

// oldFinding answers every search with one chat that Hermes lists only far
// back, as a search finds chats of any age.
type oldFinding struct{ fakeInsights }

func (oldFinding) Search(_ context.Context, _, q string) (hub.SearchReport, error) {
	return hub.SearchReport{Results: []hub.SearchResult{{BackendID: "pc", SessionID: "old-find", Title: "Old finding",
		Hits: []hub.SearchHit{{RowID: 1, Snippet: ">>>" + q + "<<< in an old chat"}}}}}, nil
}

// Pinned chats older than the listed page stay in the sidebar while other
// chats change, and the first result of a search for an old chat opens it.
// testdata/pinsearch/run.js drives the real page: Chrome on a phone and
// Firefox on a desktop. PINSEARCH_SHOTS, when set to a folder, makes the
// Chrome run save screenshots there.
func TestPinnedChatsAndSearchOpenChrome(t *testing.T) {
	t.Parallel()
	pinsAndSearch(t, chromePath(t))
}

func TestPinnedChatsAndSearchOpenFirefox(t *testing.T) {
	t.Parallel()
	pinsAndSearch(t, firefoxPath(t))
}

func pinsAndSearch(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setupWith(t, func(_ *config.Config, opts *web.Options, _ *store.Store) { opts.Insights = oldFinding{} })
	now := float64(time.Now().Unix())
	msgs := func(text string) []map[string]any {
		return []map[string]any{{kRole: roleUser, kText: text}, {kRole: roleAssistant, kText: "ok " + text}}
	}
	// Newer chats fill the page that Hermes lists; the old ones are past it.
	for i := range 260 {
		e.gw.AddSession(&gatewaytest.Session{ID: fmt.Sprintf("n%03d", i), Title: fmt.Sprintf("Newer chat %d", i), Live: true,
			StartedAt: now - 7200 - float64(i*60), LastActiveAt: now - float64(i*60), Messages: msgs("hello")})
	}
	for i, id := range []string{"pin-a", "pin-b", "pin-c"} {
		e.gw.AddSession(&gatewaytest.Session{ID: id, Title: "Pinned chat " + id, Live: true, StartedAt: 1000 + float64(i), LastActiveAt: 1000 + float64(i), Messages: msgs("pinned")})
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "old-find", Title: "Old finding", Live: true, StartedAt: 500, LastActiveAt: 500, Messages: msgs("zebrafruit")})
	api := client(t)
	m := login(t, e, api)
	for _, id := range []string{"pin-a", "pin-b", "pin-c"} {
		if s := apiJSON(t, api, http.MethodPost, e.url+"/api/sessions/pc/"+id+"/pin", m.CSRF, map[string]bool{keyPinned: true}, nil); s != http.StatusNoContent {
			t.Fatalf("pin %s = %d", id, s)
		}
	}
	// Other chats change: new chats, a running turn, a finished reply.
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	t.Cleanup(func() { stop(); <-done })
	go func() {
		defer close(done)
		for i := 0; ctx.Err() == nil; i++ {
			e.gw.AddSession(&gatewaytest.Session{ID: fmt.Sprintf("live-%d", i), Title: fmt.Sprintf("Live chat %d", i), Live: true,
				StartedAt: float64(time.Now().Unix()), LastActiveAt: float64(time.Now().Unix()), Messages: msgs("fresh")})
			e.gw.SetRunning("n000", i%2 == 0)
			select {
			case <-ctx.Done():
			case <-time.After(700 * time.Millisecond):
			}
		}
	}()
	args := []string{filepath.Join("testdata", "pinsearch", "run.js"), bin, e.url, t.TempDir()}
	cmd := browserCmd(t.Context(), t, node, args...)
	if shots := os.Getenv("PINSEARCH_SHOTS"); shots != "" {
		cmd.Env = append(os.Environ(), "PINSEARCH_SHOTS="+shots)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
