package web_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// A subagent's question answered in the hub while the chat keeps running
// settles among the messages: after a reload the card sits where it was
// answered, with newer messages below it, and nothing waits at the bottom.
// testdata/questionplacebrowser/run.js drives the real page in headless
// Chrome; STUCKCARD_SHOTS=dir keeps PNGs at 412 and 1280 px, light and dark.
func TestAnsweredSubagentQuestionSettlesInTimelineChrome(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bin := chromePath(t)
	e := setup(t)
	q, who := "relift lane windows-m4 needs to edit four tracked files in its own worktree. Allow these edits?", "subagent"
	ts := func(d time.Duration) float64 { return float64(time.Now().Add(d).Unix()) }
	e.gw.AddSession(&gatewaytest.Session{ID: askID, Title: askingTitle, Live: true, Running: true, StartedAt: 900,
		Messages: []map[string]any{
			{kRole: roleUser, kText: "start the lanes", kTimestamp: ts(-3 * time.Hour)},
			{kRole: roleAssistant, kText: "working on it", kTimestamp: ts(-2 * time.Hour)},
			{kRole: roleAssistant, kText: "newer one", kTimestamp: ts(time.Hour)},
			{kRole: roleAssistant, kText: "newest one", kTimestamp: ts(2 * time.Hour)},
		},
		Prompts: []gateway.Prompt{{Kind: gateway.PromptClarify, PromptID: promptSub1, Question: &q, Subagent: &who,
			Choices: []string{"Yes, edit those four files in wt-tables (Recommended)", "No"}}}})
	e.gw.SetCapabilities(gateway.CapClarifyCard)
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "questionplacebrowser", "run.js"), bin, e.url, t.TempDir(), q)
	cmd.Env = append(os.Environ(), "SHOT_DIR="+os.Getenv("STUCKCARD_SHOTS"))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
