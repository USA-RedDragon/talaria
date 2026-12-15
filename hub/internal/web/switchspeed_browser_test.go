package web_test

import (
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

func TestChatSwitchUnderLoadChrome(t *testing.T) {
	t.Parallel()
	chatSwitchUnderLoad(t, browserPath(t, "Chrome", true))
}

func TestChatSwitchUnderLoadFirefox(t *testing.T) {
	t.Parallel()
	chatSwitchUnderLoad(t, browserPath(t, "Firefox", true))
}

func chatSwitchUnderLoad(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setupAgent(t)
	e.gw.SetCapabilities(gateway.CapResumeTail)
	for _, id := range []string{"firstlong", "nextlong"} {
		rows := make([]map[string]any, 0, 600)
		for i := range 300 {
			rows = append(rows, map[string]any{kRole: roleUser, kText: fmt.Sprintf("Ask %d", i), keyDisplayMeta: gatewaytest.Authored("user", "")}, map[string]any{kRole: roleAssistant, kText: fmt.Sprintf("%s answer %d", id, i)})
		}
		e.gw.AddSession(&gatewaytest.Session{ID: id, Title: id, Live: true, StartedAt: 900, Messages: rows})
	}
	// HTTP/1: leave the browser its two normal stream slots. The draft and
	// quick panel reads must not take them ahead of the transcript.
	done := make(chan struct{})
	defer close(done)
	h := e.ui.Handler()
	e.front.to(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/busy":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, ": open\n\n")
			_ = http.NewResponseController(w).Flush()
		case "/api/sessions/pc/nextlong/draft", "/api/sessions/pc/nextlong/yolo":
		default:
			h.ServeHTTP(w, r)
			return
		}
		select {
		case <-done:
		case <-r.Context().Done():
		}
	}))
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "switchspeed", "run.js"), bin, e.url, t.TempDir())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Logf("%s", out)
}
