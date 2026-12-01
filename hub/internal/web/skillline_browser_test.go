package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// A skill sent as a slash command shows "Running /docgen..." until Hermes
// takes it as a prompt. The line must not come back when the chat is drawn
// again from a snapshot after the turn ended. testdata/skillline/run.js drives
// the real page: Chrome on a phone and Firefox on a desktop.
func TestSkillRunLineClearsChrome(t *testing.T) {
	t.Parallel()
	skillLine(t, chromePath(t))
}

func TestSkillRunLineClearsFirefox(t *testing.T) {
	t.Parallel()
	skillLine(t, firefoxPath(t))
}

func skillLine(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	e.gw.SetSkill("docgen", func(arg string) string { return "Run the docgen skill. " + arg })
	e.gw.AddSession(&gatewaytest.Session{ID: "s9", Title: "Skill line", Live: true, StartedAt: 900,
		Messages: []map[string]any{{kRole: roleUser, kText: textHello}, {kRole: roleAssistant, kText: "Hello back"}}})
	e.gw.AddSession(&gatewaytest.Session{ID: "s8", Title: "Other chat", Live: true, StartedAt: 800,
		Messages: []map[string]any{{kRole: roleUser, kText: textHello}, {kRole: roleAssistant, kText: "hi"}}})
	prof := t.TempDir()
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "skillline", "run.js"), bin, e.url, prof)
	go func() {
		// The skill's turn is answered once Hermes has it.
		for t.Context().Err() == nil && e.gw.Submits() == 0 {
			time.Sleep(25 * time.Millisecond)
		}
		time.Sleep(300 * time.Millisecond)
		e.gw.FinishReply("s9", "Docs are current.")
	}()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
