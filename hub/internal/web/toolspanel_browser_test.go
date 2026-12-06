package web_test

import (
	"bufio"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/agentcfg/agentcfgtest"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
)

// The Tools, skills and safety panel shows its lists at once from what the hub
// kept, though the agent and the chat answer seconds late.
// testdata/toolspanel/run.js drives the real page: Chrome on a Pixel-sized
// phone and Firefox on a desktop.
func TestToolsPanelOpensAtOnceChrome(t *testing.T) {
	t.Parallel()
	toolsPanelOpens(t, chromePath(t))
}

func TestToolsPanelOpensAtOnceFirefox(t *testing.T) {
	t.Parallel()
	toolsPanelOpens(t, firefoxPath(t))
}

func toolsPanelOpens(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setupAgent(t)
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "toolspanel", "run.js"), bin, e.url, t.TempDir())
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	ready := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			log.WriteString(sc.Text() + "\n")
			if sc.Text() == "READY" {
				close(ready)
			}
		}
	}()
	select {
	case <-ready:
	case <-done:
		_ = cmd.Wait()
		t.Fatalf("the page never got ready:\n%s", log.String())
	case <-time.After(90 * time.Second):
		t.Fatalf("the page never got ready:\n%s", log.String())
	}
	// Now the agent and the chat are slow.
	e.pc.Edit(func(a *agentcfgtest.Agent) { a.Delay = 3 * time.Second })
	e.gw.StallNext(gateway.MethodConfigGet)
	_, _ = io.WriteString(in, "go\n")
	<-done
	if err := cmd.Wait(); err != nil {
		t.Fatalf("%v\n%s", err, log.String())
	}
	if !strings.Contains(log.String(), "ok ") {
		t.Fatalf("no result:\n%s", log.String())
	}
}
