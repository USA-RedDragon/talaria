package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// A slash command Hermes answers too late is shown as unconfirmed, then as the row Hermes stored
// when the hub reads the chat again: once, in send order, never as two commands, live, after
// leaving the chat and coming back, and after a reload. testdata/unconfirmed/run.js drives the
// real page in headless Chrome.
func TestUnconfirmedCommandShowsOnceWhenStored(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bin := chromePath(t)
	e := setupService(t, nil, func(o *service.Options) {
		o.StallAfter = 200 * time.Millisecond
		o.CallTimeout = 300 * time.Millisecond
		o.LongCallTimeout = 600 * time.Millisecond
	})
	e.gw.RecordsCommands = true
	e.gw.SlowCommand(1500 * time.Millisecond)
	addBusyAndOther(e, 1764540001.0)
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "unconfirmed", "run.js"), bin, e.url, t.TempDir())
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	t.Logf("%s", out)
}
