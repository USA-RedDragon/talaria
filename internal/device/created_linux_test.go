package device_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
)

// TestCommandReportsNoCreatedPaths: the device never reports the paths that
// appear while a command runs. inotify names no process, so such a report
// holds what any other process made in that window (another chat's command,
// the user's editor, a build) as if the command had made it. A file the
// command makes itself and a file another process makes while it runs are
// both left out, and the device does not offer the created capability.
func TestCommandReportsNoCreatedPaths(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	bound := filepath.Join(home, "work", "repo")
	for _, d := range []string{filepath.Join(home, ".cache"), filepath.Join(home, "Projects"), bound} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	other := filepath.Join(home, "Projects", "someone-elses")
	hellos := make(chan protocol.Hello, 1)
	exits := make(chan protocol.Exit, 1)
	f := &fakeHub{handler: func(ctx context.Context, conn *websocket.Conn, hello protocol.Hello) {
		hellos <- hello
		// The command makes one path itself and, while it runs, a process
		// that is not part of it makes another.
		cmd := "mkdir -p \"$H/.cache/mine\" && sleep 1"
		writeJSON(ctx, conn, protocol.Exec{Type: protocol.TypeExec, ID: "c1", Cmd: "H=" + home + "; " + cmd,
			Cwd: home, Timeout: 30, Track: []string{bound}})
		time.Sleep(300 * time.Millisecond)
		if err := os.Mkdir(other, 0o755); err != nil {
			t.Error(err)
		}
		exits <- readUntilExit(ctx, t, conn, "c1").exit
		<-ctx.Done()
	}}
	srv := serve(t, f)
	start(t, options(t, srv.URL, home))

	select {
	case hello := <-hellos:
		if slices.Contains(hello.Capabilities, protocol.CapabilityCreated) {
			t.Errorf("hello capabilities %v offer %q", hello.Capabilities, protocol.CapabilityCreated)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no hello")
	}
	select {
	case exit := <-exits:
		if exit.Code != 0 || len(exit.Created) != 0 || exit.CreatedMore != 0 {
			t.Fatalf("exit %+v, want code 0 and no created paths", exit)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("no exit")
	}
}
