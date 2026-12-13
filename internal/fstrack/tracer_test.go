//go:build linux

package fstrack_test

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/USA-RedDragon/talaria/internal/fstrack"
)

func TestTracerWithoutTheServiceFailsFastAndQuietly(t *testing.T) {
	t.Parallel()
	var dials atomic.Int32
	tr := &fstrack.Tracer{Socket: "/nonexistent/fstrack.sock", Dial: func(ctx context.Context, s string) (*fstrack.Client, error) {
		dials.Add(1)
		return fstrack.Dial(ctx, s)
	}}
	for range 3 {
		if _, err := tr.Watch(ctx(t), "/x"); !errors.Is(err, fstrack.ErrUnavailable) {
			t.Fatalf("watch = %v, want unavailable", err)
		}
	}
	if n := dials.Load(); n != 1 {
		t.Errorf("dialed %d times, want 1 until the retry delay passes", n)
	}
}

func TestTracerReconnectsAfterTheServiceRestarts(t *testing.T) {
	t.Parallel()
	root, cg, id := cgroupTree(t)
	h := newHarness(t, root)
	var conns []net.Conn
	tr := &fstrack.Tracer{Dial: func(ctx context.Context, _ string) (*fstrack.Client, error) {
		a, b := net.Pipe()
		conns = append(conns, a)
		go h.srv.ServeConn(context.WithoutCancel(ctx), b, 1000)
		return fstrack.NewClient(ctx, a)
	}}
	w, err := tr.Watch(ctx(t), cg)
	if err != nil {
		t.Fatal(err)
	}
	h.src.emit(fstrack.Event{Kind: fstrack.KindAttempt, Op: fstrack.OpOpenCreate, TID: 1, UID: 1000, Cgroup: id, Path: "/w/f"})
	// The connection breaks, as when the service restarts; the watch is
	// kept for the user, and the next call dials again.
	_ = conns[0].Close()
	r, err := tr.Finish(ctx(t), w)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Created) != 1 || r.Mode != fstrack.ModeLSM {
		t.Errorf("report %+v", r)
	}
	if len(conns) != 2 {
		t.Errorf("%d connections, want 2", len(conns))
	}
}

func TestTracerOnAnUnavailableService(t *testing.T) {
	t.Parallel()
	srv := fstrack.NewServer(nil, fstrack.ServerOptions{Unavailable: "no BTF"})
	tr := &fstrack.Tracer{Dial: func(ctx context.Context, _ string) (*fstrack.Client, error) {
		a, b := net.Pipe()
		go srv.ServeConn(context.WithoutCancel(ctx), b, 1000)
		return fstrack.NewClient(ctx, a)
	}}
	if _, err := tr.Watch(ctx(t), "/x"); !errors.Is(err, fstrack.ErrUnavailable) {
		t.Errorf("watch = %v, want unavailable", err)
	}
}

// A service restart loses the watches of the commands that run: the new
// service has none of them. Finishing such a command is not a failure of the
// command; the report says only that nothing was seen, so that the reader
// falls back to what the command's words prove.
func TestTracerFinishAfterTheServiceLostTheWatchReportsIncomplete(t *testing.T) {
	t.Parallel()
	root, cg, _ := cgroupTree(t)
	var cur atomic.Pointer[harness]
	cur.Store(newHarness(t, root))
	var conns []net.Conn
	tr := &fstrack.Tracer{Dial: func(ctx context.Context, _ string) (*fstrack.Client, error) {
		a, b := net.Pipe()
		conns = append(conns, a)
		go cur.Load().srv.ServeConn(context.WithoutCancel(ctx), b, 1000)
		return fstrack.NewClient(ctx, a)
	}}
	w, err := tr.Watch(ctx(t), cg)
	if err != nil {
		t.Fatal(err)
	}
	// The service restarts: a new server with no watches, the old connection gone.
	cur.Store(newHarness(t, root))
	_ = conns[0].Close()
	r, err := tr.Finish(ctx(t), w)
	if err != nil {
		t.Fatalf("finish = %v, want a report", err)
	}
	if !r.Incomplete || r.Mode != fstrack.ModeLSM || len(r.Created) != 0 || len(r.Notes) == 0 {
		t.Errorf("report %+v, want incomplete with a note", r)
	}
}
