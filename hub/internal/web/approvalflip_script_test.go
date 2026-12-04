package web_test

import (
	"bufio"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// A chat that waits on approvals never shows them as closed, nor without
// live buttons, while a gateway takes over its carried turn and lists no
// prompts for a while: the recorder in testdata/approvalflip/run.js watches
// every mutation of the log. It drives the real page in headless Chrome and
// Firefox, and skips where node or its browser is missing.
func TestApprovalCardsNeverFlipOnHandoverChrome(t *testing.T) {
	t.Parallel()
	approvalFlip(t, chromePath(t))
}

func TestApprovalCardsNeverFlipOnHandoverFirefox(t *testing.T) {
	t.Parallel()
	approvalFlip(t, firefoxPath(t))
}

func approvalFlip(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	cmdA, cmdB := "rm -rf build-a", "rm -rf build-b"
	ask := func(id string, cmd *string) gateway.Prompt {
		return gateway.Prompt{Kind: gateway.PromptApproval, PromptID: id, Command: cmd,
			Choices: []string{gateway.ChoiceOnce, gateway.ChoiceSession, gateway.ChoiceAlways, gateway.ChoiceDeny}}
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "carry", Title: "Carried", Live: true, Running: true, StartedAt: 900,
		Messages: []map[string]any{{kRole: roleUser, kText: "clean up"}},
		Prompts:  []gateway.Prompt{ask("c-1", &cmdA), ask("c-2", &cmdB)}})
	prof := t.TempDir()
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "approvalflip", "run.js"), bin, e.url, prof)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = testWriter{t}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(out)
	step := func(want string) {
		for sc.Scan() {
			if sc.Text() == want {
				return
			}
		}
		t.Fatalf("the page script ended before %s", want)
	}
	step("step1")
	e.gw.Withdraw("carry", "c-1", "c-2")
	e.gw.NewProcess("carry")
	e.gw.DropConnections()
	_, _ = in.Write([]byte("go\n"))
	step("step2")
	e.gw.AskSilently("carry", ask("c-1", &cmdA))
	e.gw.AskSilently("carry", ask("c-2", &cmdB))
	e.gw.NewProcess("carry")
	e.gw.DropConnections()
	_, _ = in.Write([]byte("go\n"))
	for sc.Scan() {
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%v", err)
	}
}

type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) { w.t.Log(string(p)); return len(p), nil }
