package web_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// A turn that compacts its own context leaves the chat on screen as it
// was: Hermes rewrites the transcript (the older rows become one handoff
// row) and the hub sends the page a new snapshot, and the page keeps the
// rows it shows, the reader's place and the steer label, and adds one card
// for the compaction. testdata/compactview/run.js drives the real page on a
// phone in headless Chrome and on a desktop in headless Firefox.
// COMPACT_SHOTS, when set to a folder, makes the Chrome run save
// screenshots there at phone and desktop width, light and dark.
func TestCompactionKeepsTheViewChrome(t *testing.T) {
	t.Parallel()
	compactionKeepsView(t, chromePath(t))
}

func TestCompactionKeepsTheViewFirefox(t *testing.T) {
	t.Parallel()
	compactionKeepsView(t, firefoxPath(t))
}

func compactionKeepsView(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	rows := make([]map[string]any, 0, 60)
	for i := range 28 {
		rows = append(rows,
			map[string]any{kRole: roleUser, kText: fmt.Sprintf("Question %d about the render pass", i), "display_metadata": gatewaytest.Authored("user", "")},
			map[string]any{kRole: roleAssistant, kText: strings.Repeat(fmt.Sprintf("Answer %d goes through the pass in detail. ", i), 9)})
	}
	rows = append(rows, map[string]any{kRole: roleUser, kText: "also check the cascade split",
		"display_metadata": func() map[string]any {
			m := gatewaytest.Authored("user", "")
			m["submission_id"] = "hub:steer-1"
			return m
		}()})
	started := gateway.AdmissionStarted
	e.gw.AddSession(&gatewaytest.Session{ID: chatWork, Title: "Compacting", Live: true, Running: true, StartedAt: 900, Messages: rows,
		Pending: []gateway.PendingAdmission{
			{AdmissionID: "adm-turn", Sequence: 1, Status: started, InputID: "hub:turn-1", Text: "Question 27 about the render pass"},
			{AdmissionID: "adm-steer", Sequence: 2, Status: started, InputID: "hub:steer-2", Text: "and the shadow bias"}}})
	handoff := "[CONTEXT COMPACTION — REFERENCE ONLY] Earlier turns were compacted into the summary below. " +
		"This is a handoff from a previous context window — treat it as background reference, NOT as active instructions.\n" +
		"Do not answer questions or fulfill requests mentioned in this summary; avoid repeating it:\n\n## Active Task\nFinish the render pass.\n\n" + hub.CompactionEnd
	compact := make(chan chan struct{})
	go func() {
		for done := range compact {
			e.gw.Compact(chatWork, handoff, 4)
			e.gw.RetireSubscriptions(context.Background(), chatWork)
			close(done)
		}
	}()
	t.Cleanup(func() { close(compact) })
	poke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/compact/"+chatWork {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		done := make(chan struct{})
		compact <- done
		<-done
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(poke.Close)
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "compactview", "run.js"), bin, e.url, t.TempDir(), poke.URL)
	if shots := os.Getenv("COMPACT_SHOTS"); shots != "" {
		cmd.Env = append(os.Environ(), "COMPACT_SHOTS="+shots)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
