//go:build unix

package device_test

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/device"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
)

// statFake answers DiskStat from a table, counting the paths it was asked.
type statFake struct {
	mu    sync.Mutex
	stats map[string]device.DiskStat
	asked []string
}

func (s *statFake) stat(path string) (device.DiskStat, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, path)
	return s.stats[path], nil
}

func (s *statFake) set(path string, st device.DiskStat) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stats[path] = st
}

func readDisk(ctx context.Context, t *testing.T, conn *websocket.Conn) protocol.DiskFree {
	t.Helper()
	for {
		typ, data, err := readMsg(ctx, conn)
		if err != nil {
			t.Errorf("read: %v", err)
			return protocol.DiskFree{}
		}
		if typ == protocol.TypeDisk {
			var d protocol.DiskFree
			if err := json.Unmarshal(data, &d); err != nil {
				t.Errorf("disk %s: %v", data, err)
			}
			return d
		}
	}
}

// The device reports the fullest file system right after the welcome, and
// again every ping interval with the new numbers.
func TestSendsDiskReports(t *testing.T) {
	t.Parallel()
	root := realRoot(t)
	fake := &statFake{stats: map[string]device.DiskStat{
		"/home/alice/disk": {Free: 500, Total: 1000, FS: "a"},
		root:               {Free: 30, Total: 1000, FS: "b"},
	}}
	var got [2]protocol.DiskFree
	finished := make(chan struct{})
	var once atomic.Bool
	f := &fakeHub{handler: func(ctx context.Context, conn *websocket.Conn, _ protocol.Hello) {
		defer close(finished)
		got[0] = readDisk(ctx, t, conn)
		fake.set(root, device.DiskStat{Free: 10, Total: 1000, FS: "b"})
		got[1] = readDisk(ctx, t, conn)
		once.Store(true)
	}}
	srv := serve(t, f)
	opts := options(t, srv.URL, root)
	opts.Home, opts.DiskStat = "/home/alice/disk", fake.stat
	opts.PingInterval = 50 * time.Millisecond
	start(t, opts)
	wait(t, finished)
	if got[0].Type != protocol.TypeDisk || got[0].Path != root || got[0].Free != 30 || got[0].Total != 1000 {
		t.Errorf("first report = %+v", got[0])
	}
	if got[1].Free != 10 {
		t.Errorf("second report = %+v, want free 10", got[1])
	}
}

// A device whose statfs fails everywhere says nothing.
func TestNoDiskReportWithoutStats(t *testing.T) {
	t.Parallel()
	root := realRoot(t)
	finished := make(chan struct{})
	var seen atomic.Bool
	f := &fakeHub{handler: func(ctx context.Context, conn *websocket.Conn, _ protocol.Hello) {
		defer close(finished)
		ctx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
		defer cancel()
		for {
			typ, _, err := readMsg(ctx, conn)
			if err != nil {
				return
			}
			if typ == protocol.TypeDisk {
				seen.Store(true)
			}
		}
	}}
	srv := serve(t, f)
	opts := options(t, srv.URL, root)
	opts.DiskStat = func(string) (device.DiskStat, error) { return device.DiskStat{}, context.DeadlineExceeded }
	opts.PingInterval = 50 * time.Millisecond
	start(t, opts)
	wait(t, finished)
	if seen.Load() {
		t.Error("a disk report was sent although every statfs failed")
	}
}
