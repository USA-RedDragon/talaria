package device_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/created"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
)

func TestCommandReportsWhatItCreated(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	bound := filepath.Join(home, "work", "repo")
	for _, d := range []string{filepath.Join(home, ".cache"), filepath.Join(home, "Projects"), bound} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tracker := created.New(created.Options{Home: home})
	if tracker == nil {
		t.Skip("inotify unavailable")
	}
	t.Cleanup(tracker.Close)

	hellos := make(chan protocol.Hello, 1)
	exits := make(chan protocol.Exit, 2)
	f := &fakeHub{handler: func(ctx context.Context, conn *websocket.Conn, hello protocol.Hello) {
		hellos <- hello
		cmd := "mkdir -p \"$H/.cache/x/y\" && printf 1234 > \"$H/.cache/x/y/f\" && mkdir -p \"$H/.cache/gone\" && " +
			"rmdir \"$H/.cache/gone\" && printf ok > \"$B/out.txt\""
		writeJSON(ctx, conn, protocol.Exec{Type: protocol.TypeExec, ID: "c1", Cmd: "H=" + home + " B=" + bound + "; " + cmd,
			Cwd: home, Timeout: 30, Track: []string{bound}})
		exits <- readUntilExit(ctx, t, conn, "c1").exit
		writeJSON(ctx, conn, protocol.Exec{Type: protocol.TypeExec, ID: "c2", Cmd: "ls >/dev/null", Cwd: home, Timeout: 30})
		exits <- readUntilExit(ctx, t, conn, "c2").exit
		<-ctx.Done()
	}}
	srv := serve(t, f)
	opts := options(t, srv.URL, home)
	opts.Created = tracker
	start(t, opts)

	select {
	case hello := <-hellos:
		if !slices.Contains(hello.Capabilities, protocol.CapabilityCreated) {
			t.Errorf("hello capabilities %v lack %q", hello.Capabilities, protocol.CapabilityCreated)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no hello")
	}
	var exit protocol.Exit
	select {
	case exit = <-exits:
	case <-time.After(30 * time.Second):
		t.Fatal("no exit")
	}
	want := []protocol.CreatedPath{
		{Path: filepath.Join(home, ".cache", "x"), Dir: true, Size: 4},
		{Path: filepath.Join(bound, "out.txt"), Size: 2},
	}
	if exit.Code != 0 || !slices.Equal(exit.Created, want) || exit.CreatedMore != 0 {
		t.Fatalf("exit %+v, want code 0 and created %+v", exit, want)
	}
	select {
	case exit = <-exits:
	case <-time.After(30 * time.Second):
		t.Fatal("no second exit")
	}
	if len(exit.Created) != 0 {
		t.Fatalf("a command that creates nothing reported %+v", exit.Created)
	}
}
