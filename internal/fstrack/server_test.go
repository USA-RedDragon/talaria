//go:build linux

package fstrack_test

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/fstrack"
)

// fakeSource stands in for the BPF programs.
type fakeSource struct {
	mode string
	ch   chan fstrack.Event

	mu      sync.Mutex
	seq     uint64
	watched map[uint64]bool
	lost    map[uint64]uint64
	closed  chan struct{}
	once    sync.Once
}

func newFake() *fakeSource {
	return &fakeSource{mode: "lsm", ch: make(chan fstrack.Event, 1024), watched: map[uint64]bool{},
		lost: map[uint64]uint64{}, closed: make(chan struct{})}
}

func (f *fakeSource) Mode() string { return f.mode }

func (f *fakeSource) Read() (fstrack.Event, error) {
	select {
	case e := <-f.ch:
		return e, nil
	case <-f.closed:
		return fstrack.Event{}, fstrack.ErrClosed
	}
}

func (f *fakeSource) Watch(id uint64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.watched[id] = true
	return nil
}

func (f *fakeSource) Unwatch(id uint64) (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.watched, id)
	return f.lost[id], nil
}

func (f *fakeSource) Seq() (uint64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seq, nil
}

func (f *fakeSource) Close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

func (f *fakeSource) isWatched(id uint64) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.watched[id]
}

// emit sends events with the next sequence numbers.
func (f *fakeSource) emit(es ...fstrack.Event) {
	for _, e := range es {
		f.mu.Lock()
		f.seq++
		e.Seq = f.seq
		f.mu.Unlock()
		f.ch <- e
	}
}

// cgroupTree makes a fake cgroup root with user 1000's scope a.scope in it and
// returns the root, the scope's cgroup path and its id.
func cgroupTree(t *testing.T) (string, string, uint64) {
	t.Helper()
	root := t.TempDir()
	const u = "1000"
	cg := "/user.slice/user-" + u + ".slice/user@" + u + ".service/app.slice/a.scope"
	if err := os.MkdirAll(filepath.Join(root, cg), 0o755); err != nil {
		t.Fatal(err)
	}
	return root, cg, inode(t, filepath.Join(root, cg))
}

func inode(t *testing.T, path string) uint64 {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no inode")
	}
	return st.Ino
}

type harness struct {
	t   *testing.T
	src *fakeSource
	srv *fstrack.Server
}

func newHarness(t *testing.T, root string) *harness {
	t.Helper()
	return newHarnessWith(t, root, nil)
}

// newHarnessWith is newHarness with the options changed by tune.
func newHarnessWith(t *testing.T, root string, tune func(*fstrack.ServerOptions)) *harness {
	t.Helper()
	src := newFake()
	o := fstrack.ServerOptions{CgroupRoot: root, Version: testVersion, SkipFSCheck: true, DrainTimeout: 2 * time.Second}
	if tune != nil {
		tune(&o)
	}
	srv := fstrack.NewServer(src, o)
	ctx, cancel := context.WithCancel(context.Background())
	go srv.Run(ctx)
	t.Cleanup(func() {
		cancel()
		_ = src.Close()
	})
	return &harness{t: t, src: src, srv: srv}
}

// client connects as uid.
func (h *harness) client(uid uint32) *fstrack.Client {
	h.t.Helper()
	a, b := net.Pipe()
	go h.srv.ServeConn(context.Background(), b, uid)
	c, err := fstrack.NewClient(h.t.Context(), a)
	if err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = c.Close() })
	return c
}

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return c
}

func TestHelloReportsTheMode(t *testing.T) {
	t.Parallel()
	root, _, _ := cgroupTree(t)
	h := newHarness(t, root)
	c := h.client(1000)
	if c.Mode() != "lsm" || c.ServerVersion() != testVersion {
		t.Errorf("mode %q version %q", c.Mode(), c.ServerVersion())
	}
}

func TestWatchCollectsTheScopesCreatedPaths(t *testing.T) {
	t.Parallel()
	root, cg, id := cgroupTree(t)
	h := newHarness(t, root)
	c := h.client(1000)
	w, err := c.Watch(ctx(t), cg)
	if err != nil {
		t.Fatal(err)
	}
	if !h.src.isWatched(id) {
		t.Fatal("the cgroup is not in the programs' watch map")
	}
	h.src.emit(
		fstrack.Event{Kind: fstrack.KindAttempt, Op: fstrack.OpMkdir, TID: 1, PID: 1, UID: 1000, Cgroup: id, Path: pathNew},
		fstrack.Event{Kind: fstrack.KindResult, Op: fstrack.OpMkdir, TID: 1, Cgroup: id},
		fstrack.Event{Kind: fstrack.KindAttempt, Op: fstrack.OpOpenCreate, TID: 1, PID: 1, UID: 0, Cgroup: id, Path: "/w/new/f"},
		// Another cgroup's create is not this watch's.
		fstrack.Event{Kind: fstrack.KindAttempt, Op: fstrack.OpOpenCreate, TID: 2, PID: 2, UID: 1000, Cgroup: id + 99, Path: "/w/other"},
	)
	r, err := c.Unwatch(ctx(t), w)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Created) != 1 || r.Created[0].Path != pathNew || !slices.Equal(r.Created[0].UIDs, []uint32{0, 1000}) {
		t.Errorf("created = %+v", r.Created)
	}
	if h.src.isWatched(id) {
		t.Error("the cgroup is still watched after unwatch")
	}
}

func TestUnwatchWaitsForEventsAlreadySubmitted(t *testing.T) {
	t.Parallel()
	root, cg, id := cgroupTree(t)
	h := newHarness(t, root)
	c := h.client(1000)
	w, err := c.Watch(ctx(t), cg)
	if err != nil {
		t.Fatal(err)
	}
	// The kernel already numbered 50 events that the reader has not read.
	events := make([]fstrack.Event, 0, 50)
	for i := range 50 {
		events = append(events, fstrack.Event{Kind: fstrack.KindAttempt, Op: fstrack.OpOpenCreate, TID: 1, UID: 1000,
			Cgroup: id, Path: pathF + strconv.Itoa(i)})
	}
	h.src.mu.Lock()
	base := h.src.seq
	h.src.seq += uint64(len(events))
	h.src.mu.Unlock()
	go func() {
		for i, e := range events {
			e.Seq = base + uint64(i) + 1
			time.Sleep(2 * time.Millisecond)
			h.src.ch <- e
		}
	}()
	r, err := c.Unwatch(ctx(t), w)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Created) != 50 || r.Incomplete {
		t.Errorf("created %d incomplete %v, want 50 and false", len(r.Created), r.Incomplete)
	}
}

func TestWatchOfAnotherUsersCgroupIsRefused(t *testing.T) {
	t.Parallel()
	root, cg, _ := cgroupTree(t)
	h := newHarness(t, root)
	c := h.client(1001)
	if _, err := c.Watch(ctx(t), cg); !errors.Is(err, fstrack.ErrRefused) {
		t.Errorf("watch = %v, want refused", err)
	}
}

func TestWatchRefusesPathsOutsideTheUsersManager(t *testing.T) {
	t.Parallel()
	root, cg, _ := cgroupTree(t)
	h := newHarness(t, root)
	c := h.client(1000)
	for _, bad := range []string{
		"/user.slice/user-1000.slice/user@1000.service",
		"/user.slice/user-1000.slice/user@1000.service/../../user-1001.slice/user@1001.service/x",
		"/user.slice/user-1000.slice/session-1.scope",
		"/system.slice/sshd.service",
		"user.slice/user-1000.slice/user@1000.service/app.slice/a.scope",
		cg + "/missing",
		"",
	} {
		if _, err := c.Watch(ctx(t), bad); err == nil {
			t.Errorf("watch %q was accepted", bad)
		}
	}
}

func TestRootMayWatchAnyCgroup(t *testing.T) {
	t.Parallel()
	root, cg, _ := cgroupTree(t)
	h := newHarness(t, root)
	if _, err := h.client(0).Watch(ctx(t), cg); err != nil {
		t.Error(err)
	}
}

func TestAWatchOutlivesItsConnectionForTheSameUser(t *testing.T) {
	t.Parallel()
	root, cg, id := cgroupTree(t)
	h := newHarness(t, root)
	first := h.client(1000)
	w, err := first.Watch(ctx(t), cg)
	if err != nil {
		t.Fatal(err)
	}
	_ = first.Close()
	h.src.emit(fstrack.Event{Kind: fstrack.KindAttempt, Op: fstrack.OpOpenCreate, TID: 1, UID: 1000, Cgroup: id, Path: pathF})
	if _, err := h.client(1001).Unwatch(ctx(t), w); !errors.Is(err, fstrack.ErrRefused) {
		t.Errorf("another user's unwatch = %v, want refused", err)
	}
	r, err := h.client(1000).Unwatch(ctx(t), w)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Created) != 1 {
		t.Errorf("created = %+v", r.Created)
	}
}

func TestUnavailableModeRefusesWatches(t *testing.T) {
	t.Parallel()
	root, cg, _ := cgroupTree(t)
	srv := fstrack.NewServer(nil, fstrack.ServerOptions{CgroupRoot: root, SkipFSCheck: true,
		Unavailable: "the kernel has no BTF"})
	a, b := net.Pipe()
	go srv.ServeConn(context.Background(), b, 1000)
	c, err := fstrack.NewClient(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.Mode() != fstrack.ModeUnavailable || c.Reason() != "the kernel has no BTF" {
		t.Errorf("mode %q reason %q", c.Mode(), c.Reason())
	}
	if _, err := c.Watch(ctx(t), cg); !errors.Is(err, fstrack.ErrUnavailable) {
		t.Errorf("watch = %v, want unavailable", err)
	}
}

func TestLostEventsMarkTheResultIncomplete(t *testing.T) {
	t.Parallel()
	root, cg, id := cgroupTree(t)
	h := newHarness(t, root)
	c := h.client(1000)
	w, err := c.Watch(ctx(t), cg)
	if err != nil {
		t.Fatal(err)
	}
	h.src.mu.Lock()
	h.src.lost[id] = 3
	h.src.mu.Unlock()
	r, err := c.Unwatch(ctx(t), w)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Incomplete || r.Lost != 3 {
		t.Errorf("incomplete %v lost %d", r.Incomplete, r.Lost)
	}
}

func TestPerUserWatchLimit(t *testing.T) {
	t.Parallel()
	root, cg, _ := cgroupTree(t)
	src := newFake()
	srv := fstrack.NewServer(src, fstrack.ServerOptions{CgroupRoot: root, SkipFSCheck: true, MaxWatchesPerUser: 2})
	go srv.Run(context.Background())
	defer src.Close()
	a, b := net.Pipe()
	go srv.ServeConn(context.Background(), b, 1000)
	c, err := fstrack.NewClient(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for i := range 3 {
		scope := filepath.Dir(cg) + "/s" + strconv.Itoa(i) + ".scope"
		if err := os.Mkdir(filepath.Join(root, scope), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := c.Watch(ctx(t), scope)
		if i < 2 && err != nil {
			t.Fatal(err)
		}
		if i == 2 && !errors.Is(err, fstrack.ErrRefused) {
			t.Errorf("third watch = %v, want refused", err)
		}
	}
}

// A path on a kernel filesystem (procfs here) is never a path a command
// created: a process in a chroot or a sandbox that mounts /proc makes the
// mount point, and its path is relative to the process's own root.
const procPath = "/proc"

func TestPseudoFilesystemPathsAreNeverCreatedPaths(t *testing.T) {
	t.Parallel()
	root, cg, id := cgroupTree(t)
	const procMagic = 0x9fa0
	h := newHarnessWith(t, root, func(o *fstrack.ServerOptions) {
		o.FSMagic = func(_ uint32, path string) (int64, bool) {
			if path == procPath || strings.HasPrefix(path, procPath+"/") {
				return procMagic, true
			}
			return 0x0ef53, true // ext4
		}
	})
	c := h.client(1000)
	w, err := c.Watch(ctx(t), cg)
	if err != nil {
		t.Fatal(err)
	}
	h.src.emit(
		fstrack.Event{Kind: fstrack.KindAttempt, Op: fstrack.OpMkdir, TID: 1, PID: 1, UID: 1000, Cgroup: id, Path: procPath},
		fstrack.Event{Kind: fstrack.KindResult, Op: fstrack.OpMkdir, TID: 1, Cgroup: id},
		fstrack.Event{Kind: fstrack.KindAttempt, Op: fstrack.OpOpenCreate, TID: 1, PID: 1, UID: 1000, Cgroup: id, Path: "/proc/self/x"},
		fstrack.Event{Kind: fstrack.KindAttempt, Op: fstrack.OpMkdir, TID: 1, PID: 1, UID: 1000, Cgroup: id, Path: "/w/real"},
		fstrack.Event{Kind: fstrack.KindResult, Op: fstrack.OpMkdir, TID: 1, Cgroup: id},
	)
	r, err := c.Unwatch(ctx(t), w)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Created) != 1 || r.Created[0].Path != "/w/real" {
		t.Errorf("created = %+v, want only /w/real", r.Created)
	}
}

func TestIsPseudoMagicTellsTheKernelsFileSystemsFromADisk(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]bool{procPath: true, t.TempDir(): false} {
		var st syscall.Statfs_t
		if err := syscall.Statfs(path, &st); err != nil {
			t.Skipf("statfs %s: %v", path, err)
		}
		// A tmpfs or disk temp dir is never pseudo; /proc always is.
		if got := fstrack.IsPseudoMagic(int64(st.Type)); got != want { //nolint:unconvert // 32 bits elsewhere
			t.Errorf("%s: pseudo = %v, want %v", path, got, want)
		}
	}
}
