package created

import (
	"errors"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const watchMask = unix.IN_CREATE | unix.IN_MOVED_TO | unix.IN_DELETE | unix.IN_MOVED_FROM |
	unix.IN_DELETE_SELF | unix.IN_ONLYDIR | unix.IN_DONT_FOLLOW | unix.IN_EXCL_UNLINK

// readyWait is how long a command waits for the first watches to be set up.
const readyWait = 5 * time.Second

// Tracker watches the work roots and records, per running command, what it
// creates.
type Tracker struct {
	opts Options
	fd   int
	wake int

	mu      sync.Mutex
	watches map[int]watch  // inotify watch descriptor -> directory
	byPath  map[string]int // directory -> watch descriptor
	roots   map[string]bool
	full    bool
	cmds    map[string]*window
	syncs   []chan struct{}
	closed  bool
	done    chan struct{}
	ready   chan struct{}
	started sync.Once
}

type watch struct {
	path  string
	depth int
}

// window is what one command saw while it ran.
type window struct {
	created map[string]bool
	shared  map[string]bool
	deleted map[string]bool
}

// New starts a tracker. It returns nil when inotify is not available; a nil
// Tracker records nothing.
func New(opts Options) *Tracker {
	opts = opts.withDefaults()
	if opts.Home == "" {
		return nil
	}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		slog.Warn("Not tracking created files: inotify unavailable", "error", err)
		return nil
	}
	wake, err := unix.Eventfd(0, unix.EFD_CLOEXEC|unix.EFD_NONBLOCK)
	if err != nil {
		_ = unix.Close(fd)
		slog.Warn("Not tracking created files: eventfd unavailable", "error", err)
		return nil
	}
	t := &Tracker{
		opts: opts, fd: fd, wake: wake, watches: map[int]watch{}, byPath: map[string]int{},
		roots: map[string]bool{}, cmds: map[string]*window{}, done: make(chan struct{}), ready: make(chan struct{}),
	}
	go t.read()
	return t
}

// Start watches the home roots in the background.
func (t *Tracker) Start() {
	if t == nil {
		return
	}
	t.started.Do(func() {
		go func() {
			defer close(t.ready)
			for _, r := range homeRoots(t.opts.Home, t.opts.MaxDepth) {
				t.addRoot(r)
			}
		}()
	})
}

// Begin starts recording for command id. extra are more folders to watch,
// such as the chat's bound folder.
func (t *Tracker) Begin(id string, extra []string) {
	if t == nil {
		return
	}
	t.Start()
	select {
	case <-t.ready:
	case <-time.After(readyWait):
	}
	for _, dir := range extra {
		if filepath.IsAbs(dir) {
			t.addRoot(root{filepath.Clean(dir), t.opts.MaxDepth})
		}
	}
	t.flush()
	t.mu.Lock()
	if !t.closed {
		t.cmds[id] = &window{created: map[string]bool{}, shared: map[string]bool{}, deleted: map[string]bool{}}
	}
	t.mu.Unlock()
}

// End stops recording for command id and returns the top-most paths it
// created that still exist, and how many more there were past MaxPaths.
func (t *Tracker) End(id string) ([]Path, int) {
	if t == nil {
		return nil, 0
	}
	t.flush()
	t.mu.Lock()
	w := t.cmds[id]
	delete(t.cmds, id)
	t.mu.Unlock()
	if w == nil || len(w.created) == 0 {
		return nil, 0
	}
	paths := make([]string, 0, len(w.created))
	for p := range w.created {
		paths = append(paths, p)
	}
	return describe(collapse(paths), w.shared, t.opts.MaxPaths)
}

// Close stops the tracker.
func (t *Tracker) Close() {
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.closed = true
	t.mu.Unlock()
	t.poke()
	<-t.done
}

// flush waits until the reader has handled every event queued so far.
func (t *Tracker) flush() {
	ch := make(chan struct{})
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.syncs = append(t.syncs, ch)
	t.mu.Unlock()
	t.poke()
	select {
	case <-ch:
	case <-time.After(2 * time.Second):
	}
}

func (t *Tracker) poke() {
	one := uint64(1)
	_, _ = unix.Write(t.wake, (*[8]byte)(unsafe.Pointer(&one))[:])
}

func (t *Tracker) addRoot(r root) {
	t.mu.Lock()
	if t.roots[r.path] || t.closed {
		t.mu.Unlock()
		return
	}
	t.roots[r.path] = true
	t.mu.Unlock()
	t.addTree(r.path, r.depth)
}

// addTree watches dir and, depth levels down, the directories below it.
func (t *Tracker) addTree(dir string, depth int) {
	if !t.add(dir, depth) || depth <= 0 {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() && !skipDir(e.Name()) {
			t.addTree(filepath.Join(dir, e.Name()), depth-1)
		}
	}
}

func (t *Tracker) add(dir string, depth int) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return false
	}
	if wd, ok := t.byPath[dir]; ok {
		if t.watches[wd].depth < depth {
			t.watches[wd] = watch{dir, depth}
		}
		return true
	}
	if len(t.watches) >= t.opts.MaxWatches {
		t.degrade("watch budget reached", nil)
		return false
	}
	wd, err := unix.InotifyAddWatch(t.fd, dir, watchMask)
	if err != nil {
		if errors.Is(err, unix.ENOSPC) || errors.Is(err, unix.ENOMEM) {
			t.degrade("kernel watch limit reached", err)
		}
		return false
	}
	t.watches[wd] = watch{dir, depth}
	t.byPath[dir] = wd
	return true
}

func (t *Tracker) degrade(why string, err error) {
	if t.full {
		return
	}
	t.full = true
	slog.Warn("Tracking created files only down to the directories watched so far", "reason", why,
		"watches", len(t.watches), "error", err)
}

func (t *Tracker) read() {
	defer close(t.done)
	buf := make([]byte, 64*1024)
	if t.fd < 0 || t.fd > math.MaxInt32 || t.wake < 0 || t.wake > math.MaxInt32 {
		return
	}
	fds := []unix.PollFd{{Fd: int32(t.fd), Events: unix.POLLIN}, {Fd: int32(t.wake), Events: unix.POLLIN}}
	for {
		_, err := unix.Poll(fds, -1)
		if err != nil && !errors.Is(err, unix.EINTR) {
			slog.Warn("Created-file tracker stopped", "error", err)
			break
		}
		var drained [8]byte
		_, _ = unix.Read(t.wake, drained[:])
		t.drain(buf)
		t.mu.Lock()
		syncs := t.syncs
		t.syncs = nil
		closed := t.closed
		t.mu.Unlock()
		for _, ch := range syncs {
			close(ch)
		}
		if closed {
			break
		}
	}
	_ = unix.Close(t.fd)
	_ = unix.Close(t.wake)
}

func (t *Tracker) drain(buf []byte) {
	for {
		n, err := unix.Read(t.fd, buf)
		if n <= 0 || err != nil {
			return
		}
		var newDirs []watch
		for off := 0; off+unix.SizeofInotifyEvent <= n; {
			ev := (*unix.InotifyEvent)(unsafe.Pointer(&buf[off]))
			nameEnd := off + unix.SizeofInotifyEvent + int(ev.Len)
			name := ""
			if ev.Len > 0 && nameEnd <= n {
				raw := buf[off+unix.SizeofInotifyEvent : nameEnd]
				for i, b := range raw {
					if b == 0 {
						raw = raw[:i]
						break
					}
				}
				name = string(raw)
			}
			off = nameEnd
			if d, ok := t.event(int(ev.Wd), ev.Mask, name); ok {
				newDirs = append(newDirs, d)
			}
		}
		for _, d := range newDirs {
			if !skipDir(filepath.Base(d.path)) {
				t.addTree(d.path, d.depth)
			}
		}
	}
}

// event records one inotify event. It returns a new directory to watch.
func (t *Tracker) event(wd int, mask uint32, name string) (watch, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if mask&unix.IN_Q_OVERFLOW != 0 {
		slog.Warn("Created-file tracker missed events: inotify queue overflowed")
		return watch{}, false
	}
	w, ok := t.watches[wd]
	if mask&(unix.IN_IGNORED|unix.IN_DELETE_SELF) != 0 {
		if ok && mask&unix.IN_IGNORED != 0 {
			delete(t.watches, wd)
			if t.byPath[w.path] == wd {
				delete(t.byPath, w.path)
			}
		}
		return watch{}, false
	}
	if !ok || name == "" {
		return watch{}, false
	}
	p := filepath.Join(w.path, name)
	switch {
	case mask&unix.IN_CREATE != 0 || mask&unix.IN_MOVED_TO != 0 && mask&unix.IN_ISDIR != 0:
		// A file renamed into place may replace one that existed before
		// (an atomic save), so only a directory moved in counts.
		shared := len(t.cmds) > 1
		for _, c := range t.cmds {
			if c.deleted[p] {
				continue
			}
			c.created[p] = true
			if shared {
				c.shared[p] = true
			}
		}
		if mask&unix.IN_ISDIR != 0 && w.depth > 0 {
			return watch{p, w.depth - 1}, true
		}
	case mask&(unix.IN_DELETE|unix.IN_MOVED_FROM) != 0:
		for _, c := range t.cmds {
			if c.created[p] {
				delete(c.created, p)
				delete(c.shared, p)
			} else {
				c.deleted[p] = true
			}
		}
	}
	return watch{}, false
}
