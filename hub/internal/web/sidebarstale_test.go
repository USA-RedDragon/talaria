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

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// The sidebar must never shrink because Hermes failed, stalled or was
// canceled in a read: the pinned chats past the newest page and the newest
// page itself stay as the last good list had them.

func sidebarOldPins() []string { return []string{"old-a", "old-b", "old-c", "old-d"} }

// sidebarEnv has 260 recent chats and four pinned chats past the newest
// page, lists them once while Hermes answers, and returns what that list had.
func sidebarEnv(t *testing.T) (*hubEnv, *http.Client, map[string]listedJSON) {
	t.Helper()
	e := setupService(t, nil, func(o *service.Options) {
		o.ListFast = 100 * time.Millisecond
		o.DeepFor, o.DeepRetry = 20*time.Millisecond, 20*time.Millisecond
	})
	now := float64(time.Now().Unix())
	for i := range 260 {
		e.gw.AddSession(&gatewaytest.Session{ID: fmt.Sprintf("n%03d", i), Title: fmt.Sprintf("Newer %d", i), Live: true,
			StartedAt: now - 3600 - float64(i*60), LastActiveAt: now - float64(i*60),
			Messages: []map[string]any{{kRole: roleUser, kText: textHello}, {kRole: roleAssistant, kText: textHiThere}}})
	}
	for i, id := range sidebarOldPins() {
		e.gw.AddSession(&gatewaytest.Session{ID: id, Title: id, Live: true, StartedAt: float64(100 + i), LastActiveAt: float64(100 + i),
			Messages: []map[string]any{{kRole: roleUser, kText: textHello}, {kRole: roleAssistant, kText: textHiThere}}})
	}
	c := client(t)
	m := login(t, e, c)
	for _, id := range sidebarOldPins() {
		if s := apiJSON(t, c, http.MethodPost, e.url+"/api/sessions/pc/"+id+"/pin", m.CSRF, map[string]bool{keyPinned: true}, nil); s != http.StatusNoContent {
			t.Fatalf("pin %s = %d", id, s)
		}
	}
	good := listed(t, e, c)
	for _, id := range sidebarOldPins() {
		if !good[id].Pinned {
			t.Fatalf("before the failure %s is %+v, want listed and pinned", id, good[id])
		}
	}
	return e, c, good
}

func sameSidebar(t *testing.T, what string, got, want map[string]listedJSON) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s: %d chats listed, want %d", what, len(got), len(want))
	}
	for id, w := range want {
		if g, ok := got[id]; !ok || g.Pinned != w.Pinned {
			t.Errorf("%s: chat %s is %+v (listed %v), want pinned=%v listed", what, id, g, ok, w.Pinned)
		}
	}
}

func TestSidebarKeepsEveryChatWhenHermesRefusesTheList(t *testing.T) {
	t.Parallel()
	e, c, good := sidebarEnv(t)
	e.gw.RefuseCalls("session.list", "internal_error")
	for i := range 4 {
		time.Sleep(60 * time.Millisecond)
		sameSidebar(t, fmt.Sprintf("read %d, list refused", i), listed(t, e, c), good)
	}
}

func TestSidebarKeepsEveryChatWhenHermesStopsAnswering(t *testing.T) {
	t.Parallel()
	e, c, good := sidebarEnv(t)
	release := e.gw.Silence()
	t.Cleanup(release)
	for i := range 3 {
		time.Sleep(60 * time.Millisecond)
		sameSidebar(t, fmt.Sprintf("read %d, gateway silent", i), listed(t, e, c), good)
	}
	release()
	sameSidebar(t, "after the gateway answers again", listed(t, e, c), good)
}

// A page that gives up on its request (the user navigates away) must not
// leave a failure behind that empties the next page's list.
func TestSidebarSurvivesACanceledRequest(t *testing.T) {
	t.Parallel()
	e, c, good := sidebarEnv(t)
	release := e.gw.Silence()
	t.Cleanup(release)
	for range 3 {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.url+"/api/sessions", nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp, err := c.Do(req); err == nil {
			_ = resp.Body.Close()
		}
		cancel()
	}
	release()
	sameSidebar(t, "after canceled requests", listed(t, e, c), good)
}

// A change the user just made makes the hub's kept list out of date, so a
// slow Hermes is answered with the hub's copy of the newest page: the pinned
// chats past it must still be listed, as in the list before.
func TestSidebarKeepsPinsWhileTheFreshListIsOnItsWay(t *testing.T) {
	t.Parallel()
	e, c, good := sidebarEnv(t)
	release := e.gw.Silence()
	t.Cleanup(release)
	m := login(t, e, c)
	if s := apiJSON(t, c, http.MethodPost, e.url+"/api/sessions/pc/"+sidebarOldPins()[0]+"/pin", m.CSRF, map[string]bool{keyPinned: true}, nil); s != http.StatusNoContent {
		t.Fatalf("pin = %d", s)
	}
	for i := range 3 {
		sameSidebar(t, fmt.Sprintf("read %d, fresh list on its way", i), listed(t, e, c), good)
	}
}

// The page's sidebar keeps every chat it showed when Hermes fails or stalls
// after the first load and the page reads its list again.
// testdata/sidebarstale/run.js drives the real page in headless Chrome.
func TestSidebarKeepsItsChatsWhenHermesFailsChrome(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(*gatewaytest.Gateway) func(){
		"list-refused": func(g *gatewaytest.Gateway) func() { g.RefuseCalls("session.list", "internal_error"); return func() {} },
		"list-silent":  func(g *gatewaytest.Gateway) func() { return g.Silence() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			node, err := exec.LookPath("node")
			if err != nil {
				t.Skip("node is not installed")
			}
			bin := chromePath(t)
			e, _, _ := sidebarEnv(t)
			ctl := t.TempDir()
			cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "sidebarstale", "run.js"), bin, e.url, t.TempDir(), ctl)
			var out []byte
			done := make(chan error, 1)
			go func() { var err error; out, err = cmd.CombinedOutput(); done <- err }()
			for end := time.Now().Add(40 * time.Second); ; time.Sleep(50 * time.Millisecond) {
				if _, err := os.Stat(filepath.Join(ctl, "loaded")); err == nil {
					break
				}
				select {
				case err := <-done:
					t.Fatalf("the page ended before it loaded: %v\n%s", err, out)
				default:
				}
				if time.Now().After(end) {
					t.Fatal("the page never loaded the sidebar")
				}
			}
			release := fail(e.gw)
			t.Cleanup(release)
			if err := os.WriteFile(filepath.Join(ctl, "broken"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
		})
	}
}
