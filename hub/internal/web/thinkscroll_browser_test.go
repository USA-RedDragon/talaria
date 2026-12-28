package web_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

func TestStreamingThinkingFollowsUnreadTextChrome(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	chrome := chromePath(t)
	e := setup(t)
	const sid = "think-scroll"
	const notes = 12
	messages := make([]map[string]any, 0, 2*notes+3)
	messages = append(messages,
		map[string]any{kRole: roleUser, kText: "Help me organize a neighborhood seed swap."},
		map[string]any{kRole: roleAssistant, ilThink: strings.Repeat("This is an older, finished thinking block.\n", 36), kText: "Start with a date and a venue."},
	)
	for i := range notes {
		messages = append(messages, map[string]any{kRole: roleUser, kText: fmt.Sprintf("Planning note %d", i)},
			map[string]any{kRole: roleAssistant, kText: "Keep the exchange simple: label the seeds, share planting notes, and make room for new gardeners."})
	}
	messages = append(messages, map[string]any{kRole: roleUser, kText: "What should we check before inviting everyone?"})
	e.gw.AddSession(&gatewaytest.Session{ID: sid, Title: "Plan a seed swap", Live: true, StartedAt: 900, Messages: messages})
	mux := http.NewServeMux()
	trigger := func(run func()) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			run()
			w.WriteHeader(http.StatusNoContent)
		}
	}
	mux.HandleFunc("GET /start", trigger(func() {
		e.gw.SetRunning(sid, true)
		e.gw.Publish(sid, hub.KindMessageStart, map[string]any{})
	}))
	var opening strings.Builder
	for i := range 32 {
		fmt.Fprintf(&opening, "%d. Check seed labels, table space, and signs.\n", i+1)
	}
	for step, text := range map[string]string{
		"opening": opening.String(),
		"rain":    "\nReserve one table for new gardeners.\nAsk volunteers to bring spare envelopes.\nLatest thought: confirm the rain plan before sending invitations.",
		"light":   "\nKeep a spare table near the entrance.",
		"dark":    "\nPost the rain plan beside the entrance.",
		"aisle":   "\nKeep the access aisle clear.",
		"sign-in": "\nHave a sign-in sheet available.",
		"setup":   "\nCheck that the room opens early for setup.",
		"invite":  "\nThe invite is ready for review.",
	} {
		mux.HandleFunc("GET /"+step, trigger(func() {
			e.gw.Publish(sid, hub.KindReasoningDelta, map[string]any{kText: text})
		}))
	}
	poke := httptest.NewServer(mux)
	t.Cleanup(poke.Close)
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "thinkscroll", "run.js"), chrome, e.url, t.TempDir(), poke.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
