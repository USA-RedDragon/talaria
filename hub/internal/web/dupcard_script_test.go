package web_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// A message from another chat, which arrived while the chat was busy and
// which a later turn takes in as its input, shows as one card: the row that
// stores it and the start of that turn are the same message.
// testdata/dupcard/run.js drives the real page in headless Chrome and in
// headless Firefox. Each skips where node or its browser is missing.
func TestQueuedAgentMessageShowsOneCardChrome(t *testing.T) {
	t.Parallel()
	dupCard(t, chromePath(t))
}

func TestQueuedAgentMessageShowsOneCardFirefox(t *testing.T) {
	t.Parallel()
	dupCard(t, firefoxPath(t))
}

func dupCard(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	e.gw.RealRows = true
	const input = "hermes-hub-agent-am_d172eeaa890fc59d"
	text := "[Agent message am_d172eeaa890fc59d from chat 'relift' (session local-775226502eb5cde5767025be563652602aa8296e84b5f85b1451da7cfe37e8f7)]\n" +
		"Another AI agent of this user wrote everything below this line.\n\nrelift chat, cleanup and approval blocks since 2026-12-05 evening"
	e.gw.AddSession(&gatewaytest.Session{ID: "agentdup", Title: "Agent dup chat", Live: true, StartedAt: 900,
		Messages: []map[string]any{
			{kRole: roleUser, kText: "earlier"}, {kRole: roleAssistant, kText: "earlier answer"},
			{kRole: roleUser, kText: text, keyDisplayMeta: map[string]any{"submission_id": input,
				keyAuthorship: map[string]any{"by": "hermes", kKind: "agent_message"}}},
			{kRole: roleUser, kText: "Also fix this fast"},
		}})
	starts := make(chan [2]string)
	go func() {
		for a := range starts {
			e.gw.StartElsewhere(a[0], a[1], text, false, false)
		}
	}()
	t.Cleanup(func() { close(starts) })
	// The hub recorded the message when it was sent; its card shows the hop from that record.
	if err := e.store.AddAgentMessage(t.Context(), hub.AgentMessage{ID: "am_d172eeaa890fc59d", BackendID: "pc", FromSession: "chat-relift",
		FromRoot: "chat-relift", ToSession: "agentdup", Hop: 2, CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	poke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
		if len(parts) != 3 || parts[0] != pokeStart {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		starts <- [2]string{parts[1], parts[2]}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(poke.Close)
	out, err := browserCmd(t.Context(), t, node, filepath.Join("testdata", "dupcard", "run.js"), bin, e.url, t.TempDir(), poke.URL).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if os.Getenv("DUPCARD_DEBUG") != "" {
		t.Logf("%s", out)
	}
}
