package web_test

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// The real page learns of chats made elsewhere, turns that start elsewhere and its own
// chat's activity from the chat stream, with no polling: testdata/listpush/run.js
// drives it in headless Chrome and Firefox and counts its requests.
func TestListPushChrome(t *testing.T) {
	t.Parallel()
	listPushPage(t, chromePath(t))
}

func TestListPushFirefox(t *testing.T) {
	t.Parallel()
	listPushPage(t, firefoxPath(t))
}

func listPushPage(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := pushHub(t)
	msgs := []map[string]any{{kRole: roleUser, kText: textHello}, {kRole: roleAssistant, kText: textHiThere}}
	e.gw.AddSession(&gatewaytest.Session{ID: "busy", Title: "Busy elsewhere", Live: true, StartedAt: 300, Messages: msgs})
	e.gw.AddSession(&gatewaytest.Session{ID: "pinned-old", Title: "Pinned", Live: true, StartedAt: 50, Messages: msgs})
	c := client(t)
	m := login(t, e, c)
	if s := apiJSON(t, c, http.MethodPost, e.url+"/api/sessions/pc/pinned-old/pin", m.CSRF, map[string]bool{keyPinned: true}, nil); s != http.StatusNoContent {
		t.Fatalf("pin = %d", s)
	}
	ctl := t.TempDir()
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "listpush", "run.js"), bin, e.url, t.TempDir(), ctl)
	var out []byte
	done := make(chan error, 1)
	go func() { var err error; out, err = cmd.CombinedOutput(); done <- err }()
	for end := time.Now().Add(60 * time.Second); ; time.Sleep(30 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(ctl, "open")); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("the page ended before it opened the chat: %v\n%s", err, out)
		default:
		}
		if time.Now().After(end) {
			t.Fatal("the page never opened the chat")
		}
	}
	e.gw.AddSession(&gatewaytest.Session{ID: chatElsewhere, Title: "From the TUI", Live: true, StartedAt: 9000, Messages: msgs})
	e.gw.SetRunning("busy", true)
	if err := os.WriteFile(filepath.Join(ctl, "made"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	e.gw.SessionsChanged([]string{chatElsewhere, "busy"})
	if err := <-done; err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
