package device_test

import (
	"context"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
)

// diskOf is the disk report the hub holds for a computer of alice's.
func (e *env) diskOf(t *testing.T, id string) (free, total uint64, path string, ok bool) {
	t.Helper()
	cs, err := e.a.dev.Computers(context.Background(), userAlice)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cs {
		if c.ID == id && c.Disk != nil {
			return c.Disk.Free, c.Disk.Total, c.Disk.Path, true
		}
	}
	return 0, 0, "", false
}

func TestExecLegKeepsTheDiskReportAndDoesNotForwardIt(t *testing.T) {
	t.Parallel()
	stores(t, func(t *testing.T, st *store.Store) {
		e := setup(t, st)
		tok, id := e.pair(e.a)
		c, pc := e.connectExec(e.a, tok)
		e.plugin.Connect(id, deviceName, protocol.Hello{Hostname: hostName, OS: osLinux, Home: homeDir, Roots: []string{homeDir}})
		if _, _, _, ok := e.diskOf(t, id); ok {
			t.Fatal("a disk report before the device sent one")
		}
		writeJSON(t, c, protocol.DiskFree{Type: protocol.TypeDisk, Path: homeDir, Free: 3_200_000_000, Total: 1_800_000_000_000})
		// A later message of the leg that the plugin does see, so that the
		// disk report has certainly been through the hub by then.
		writeJSON(t, c, protocol.Ping{Type: protocol.TypePong, Seq: 1})
		select {
		case m := <-pc.Messages:
			if string(m) != `{"type":"pong","seq":1}` {
				t.Fatalf("plugin got %s first; the disk report must not reach it", m)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("pong not relayed")
		}
		free, total, path, ok := e.diskOf(t, id)
		if !ok || free != 3_200_000_000 || total != 1_800_000_000_000 || path != homeDir {
			t.Fatalf("disk = %d of %d at %q, %v", free, total, path, ok)
		}
		writeJSON(t, c, protocol.DiskFree{Type: protocol.TypeDisk, Path: "/work", Free: 1, Total: 10})
		deadline := time.Now().Add(5 * time.Second)
		for {
			if free, _, _, _ := e.diskOf(t, id); free == 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the newer report did not replace the first")
			}
			time.Sleep(10 * time.Millisecond)
		}
		_ = c.Close(websocket.StatusNormalClosure, "bye")
		deadline = time.Now().Add(5 * time.Second)
		for {
			if _, _, _, ok := e.diskOf(t, id); !ok {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("the disk report outlived the leg")
			}
			time.Sleep(10 * time.Millisecond)
		}
	})
}
