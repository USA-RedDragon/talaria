package fstrack

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// Source is where events come from: the BPF programs, or a fake in tests.
type Source interface {
	// Mode is ModeLSM or ModeFentry.
	Mode() string
	// Read blocks for the next event. It returns ErrClosed once Close
	// was called.
	Read() (Event, error)
	// Watch adds a cgroup id to the programs' filter.
	Watch(cgroup uint64) error
	// Unwatch removes it and returns how many of its events were lost.
	Unwatch(cgroup uint64) (uint64, error)
	// Seq is the sequence number of the last event the programs
	// submitted.
	Seq() (uint64, error)
	Close() error
}

// ServerOptions configure a Server.
type ServerOptions struct {
	// CgroupRoot is the cgroup2 mount, /sys/fs/cgroup by default.
	CgroupRoot string
	// Version is the talaria version the service reports.
	Version string
	// Unavailable says why there is no source; the service then refuses
	// every watch with it.
	Unavailable string
	// SkipFSCheck skips the check that a watched path is on cgroup2, for
	// tests.
	SkipFSCheck bool
	// DrainTimeout bounds how long an unwatch waits for the events the
	// kernel already has; 2s by default.
	DrainTimeout time.Duration
	// MaxWatchesPerUser bounds each user's watches; 1024 by default.
	MaxWatchesPerUser int
	// TreeLimit bounds the paths of one watch; DefaultTreeLimit by default.
	TreeLimit int
	// OrphanTTL is how long a watch whose connection closed stays for
	// another connection of its user to end it; 6h by default. A watch
	// whose cgroup is gone goes after GoneTTL, 10m by default.
	OrphanTTL, GoneTTL time.Duration
	// Procs lists the processes in the cgroup at a cgroup path and below;
	// the cgroup files and /proc by default.
	Procs func(cgroup string) []Proc
	// Linked says whether processes a and b share a pipe or a pty;
	// /proc/<pid>/fd by default.
	Linked func(a, b int) bool
	// FSMagic gives the file system type (statfs f_type) under path as the
	// process pid sees it; ok is false when it cannot be told. A change on
	// a kernel file system (proc, sys, cgroup, ...) is dropped. The
	// process's own view by default.
	FSMagic func(pid uint32, path string) (magic int64, ok bool)
	// Docker asks the docker daemon about a container; its socket by
	// default.
	Docker func(id string) (DockerInfo, error)
}

const (
	retainedWatchTTL      = 24 * time.Hour
	maxRetainedWatches    = 256
	maxRetainedWatchBytes = 64 << 20
)

type retainedWatch struct {
	uid     uint32
	expires time.Time
	data    []byte
}

type watch struct {
	id          string
	uid         uint32
	cgroup      string
	cgid        uint64
	tree        *Tree
	owner       uint64
	orphaned    time.Time
	notes       []string
	adoptedLost uint64 // includes units that ended before the command
}

// Server is the file tracking service: it keeps the watches of its
// clients and feeds them the events of the source.
type Server struct {
	src Source
	o   ServerOptions

	mu            sync.Mutex
	watches       map[string]*watch
	retained      map[string]retainedWatch
	retainedOrder []string
	retainedBytes int
	byCg          map[uint64]*watch
	adopt         map[uint64]*adoption
	pair          Pairer
	// low is the highest sequence number up to which every event was
	// read; ahead holds the ones read past a gap.
	low     uint64
	ahead   map[uint64]struct{}
	tick    chan struct{}
	waiters int
	events  uint64
	conns   uint64
}

// NewServer returns a service for src; src is nil when the programs could
// not be loaded, and o.Unavailable says why.
func NewServer(src Source, o ServerOptions) *Server {
	if o.CgroupRoot == "" {
		o.CgroupRoot = "/sys/fs/cgroup"
	}
	if o.DrainTimeout <= 0 {
		o.DrainTimeout = 2 * time.Second
	}
	if o.MaxWatchesPerUser <= 0 {
		o.MaxWatchesPerUser = 1024
	}
	if o.OrphanTTL <= 0 {
		o.OrphanTTL = 6 * time.Hour
	}
	if o.GoneTTL <= 0 {
		o.GoneTTL = 10 * time.Minute
	}
	if src == nil && o.Unavailable == "" {
		o.Unavailable = "no event source"
	}
	return &Server{src: src, o: o, watches: map[string]*watch{}, retained: map[string]retainedWatch{}, byCg: map[uint64]*watch{}, adopt: map[uint64]*adoption{},
		ahead: map[uint64]struct{}{}, tick: make(chan struct{})}
}

// Mode is the service's mode.
func (s *Server) Mode() string {
	if s.src == nil {
		return ModeUnavailable
	}
	return s.src.Mode()
}

// Run reads events until ctx ends or the source closes, and drops
// abandoned watches.
func (s *Server) Run(ctx context.Context) {
	if s.src == nil {
		<-ctx.Done()
		return
	}
	go s.janitor(ctx)
	go func() {
		<-ctx.Done()
		_ = s.src.Close()
	}()
	for {
		e, err := s.src.Read()
		if err != nil {
			if !errors.Is(err, ErrClosed) {
				slog.Error("Reading file events failed", "error", err)
			}
			return
		}
		s.handle(ctx, e)
	}
}

func (s *Server) handle(ctx context.Context, e Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events++
	if e.Seq == s.low+1 {
		s.low++
		for {
			if _, ok := s.ahead[s.low+1]; !ok {
				break
			}
			delete(s.ahead, s.low+1)
			s.low++
		}
	} else if e.Seq > s.low {
		s.ahead[e.Seq] = struct{}{}
	}
	switch e.Kind {
	case KindCgMkdir:
		s.cgroupMade(ctx, e)
	case KindCgRmdir:
		s.cgroupGone(e.Cgroup)
	case KindAttempt, KindResult:
		if c, ok := s.pair.Add(e); ok {
			s.route(c)
		}
	}
	if s.events%4096 == 0 && s.low > 1<<16 {
		s.pair.Sweep(s.low - 1<<16)
	}
	if s.waiters > 0 {
		close(s.tick)
		s.tick = make(chan struct{})
	}
}

// drain waits until every event up to the source's current sequence
// number is read. It returns false when it timed out.
func (s *Server) drain(ctx context.Context) bool {
	target, err := s.src.Seq()
	if err != nil {
		slog.Warn("Reading the event fence failed", "error", err)
		return false
	}
	deadline := time.NewTimer(s.o.DrainTimeout)
	defer deadline.Stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.low < target {
		s.waiters++
		tick := s.tick
		s.mu.Unlock()
		select {
		case <-tick:
		case <-deadline.C:
			s.mu.Lock()
			s.waiters--
			return false
		case <-ctx.Done():
			s.mu.Lock()
			s.waiters--
			return false
		}
		s.mu.Lock()
		s.waiters--
	}
	return true
}

func (s *Server) janitor(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sweepOrphans(ctx, time.Now())
		}
	}
}

func (s *Server) sweepOrphans(ctx context.Context, now time.Time) {
	s.mu.Lock()
	s.trimRetained(now, 0)
	var drop []*watch
	for _, w := range s.watches {
		if s.orphanExpired(w, now) {
			drop = append(drop, w)
		}
	}
	s.mu.Unlock()
	if len(drop) == 0 || ctx.Err() != nil {
		return
	}
	s.drain(ctx)
	for _, w := range drop {
		if ctx.Err() != nil {
			return
		}
		s.mu.Lock()
		if s.watches[w.id] == w && s.orphanExpired(w, now) {
			slog.Info("Ending an abandoned watch", "uid", w.uid, "cgroup", w.cgroup)
			s.retain(w, s.finishWatch(w, true), now)
		}
		s.mu.Unlock()
	}
}

func (s *Server) orphanExpired(w *watch, now time.Time) bool {
	if w.owner != 0 || w.orphaned.IsZero() {
		return false
	}
	age := now.Sub(w.orphaned)
	if age > s.o.OrphanTTL {
		return true
	}
	if age <= s.o.GoneTTL {
		return false
	}
	_, err := os.Lstat(filepath.Join(s.o.CgroupRoot, w.cgroup))
	return errors.Is(err, os.ErrNotExist)
}

func (s *Server) trimRetained(now time.Time, incoming int) {
	for len(s.retainedOrder) > 0 {
		id := s.retainedOrder[0]
		r := s.retained[id]
		extra := 0
		if incoming > 0 {
			extra = 1
		}
		if now.Before(r.expires) && len(s.retainedOrder)+extra <= maxRetainedWatches && s.retainedBytes+incoming <= maxRetainedWatchBytes {
			return
		}
		s.retainedBytes -= len(r.data)
		delete(s.retained, id)
		s.retainedOrder[0] = ""
		s.retainedOrder = s.retainedOrder[1:]
	}
}

func (s *Server) retain(w *watch, r *Report, now time.Time) {
	data, err := json.Marshal(r)
	if err != nil || len(data) > maxRetainedWatchBytes {
		slog.Warn("Could not retain an abandoned watch report", "id", w.id, "bytes", len(data), "error", err)
		return
	}
	s.trimRetained(now, len(data))
	s.retained[w.id] = retainedWatch{uid: w.uid, expires: now.Add(retainedWatchTTL), data: data}
	s.retainedOrder = append(s.retainedOrder, w.id)
	s.retainedBytes += len(data)
}

// resolve checks that uid may watch the cgroup at cg and returns its id.
// A user may watch only cgroups under its own systemd user manager; root
// may watch any.
func (s *Server) resolve(uid uint32, cg string) (uint64, error) {
	if cg == "" || cg[0] != '/' || path.Clean(cg) != cg || cg == "/" {
		return 0, fmt.Errorf("%w: %q is not a clean absolute cgroup path", ErrRefused, cg)
	}
	if uid != 0 {
		prefix := fmt.Sprintf("/user.slice/user-%d.slice/user@%d.service/", uid, uid)
		if !strings.HasPrefix(cg, prefix) {
			return 0, fmt.Errorf("%w: %s is not under your user manager (%s)", ErrRefused, cg, prefix)
		}
	}
	full := filepath.Join(s.o.CgroupRoot, cg)
	fi, err := os.Lstat(full)
	if err != nil {
		return 0, fmt.Errorf("%w: %w", ErrRefused, err)
	}
	if !fi.IsDir() {
		return 0, fmt.Errorf("%w: %s is not a cgroup", ErrRefused, cg)
	}
	if !s.o.SkipFSCheck {
		var st unix.Statfs_t
		if err := unix.Statfs(full, &st); err != nil {
			return 0, fmt.Errorf("%w: %w", ErrRefused, err)
		}
		if st.Type != unix.CGROUP2_SUPER_MAGIC {
			return 0, fmt.Errorf("%w: %s is not on cgroup2", ErrRefused, cg)
		}
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("%w: no inode for %s", ErrRefused, cg)
	}
	return st.Ino, nil
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func (s *Server) startWatch(conn uint64, uid uint32, cg string) (string, error) {
	if s.src == nil {
		return "", fmt.Errorf("%w: %s", ErrUnavailable, s.o.Unavailable)
	}
	cgid, err := s.resolve(uid, cg)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	n := 0
	for _, w := range s.watches {
		if w.uid == uid {
			n++
		}
	}
	if n >= s.o.MaxWatchesPerUser {
		s.mu.Unlock()
		return "", fmt.Errorf("%w: %d watches already", ErrRefused, n)
	}
	if s.byCg[cgid] != nil {
		s.mu.Unlock()
		return "", fmt.Errorf("%w: %s is already watched", ErrRefused, cg)
	}
	w := &watch{id: newID(), uid: uid, cgroup: cg, cgid: cgid, tree: NewTree(s.o.TreeLimit), owner: conn}
	s.watches[w.id] = w
	s.byCg[cgid] = w
	s.mu.Unlock()
	if err := s.src.Watch(cgid); err != nil {
		s.mu.Lock()
		delete(s.watches, w.id)
		delete(s.byCg, cgid)
		s.mu.Unlock()
		return "", err
	}
	return w.id, nil
}

func (s *Server) endWatch(ctx context.Context, uid uint32, id string, retain bool) (*Report, error) {
	s.mu.Lock()
	w := s.watches[id]
	if w != nil && w.uid == uid {
		s.mu.Unlock()
		drained := s.drain(ctx)
		s.mu.Lock()
		if s.watches[id] == w {
			r := s.finishWatch(w, !drained)
			if retain {
				s.retain(w, r, time.Now())
			}
			s.mu.Unlock()
			return r, nil
		}
	}
	cached, ok := s.retained[id]
	s.mu.Unlock()
	if !ok || cached.uid != uid || !time.Now().Before(cached.expires) {
		return nil, fmt.Errorf("%w: no watch %q of yours", ErrNoWatch, id)
	}
	var r Report
	if err := json.Unmarshal(cached.data, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Server) finishWatch(w *watch, incomplete bool) *Report {
	units := s.unitsOf(w)
	delete(s.watches, w.id)
	delete(s.byCg, w.cgid)
	s.dropAdopted(w)
	lost, err := s.src.Unwatch(w.cgid)
	lost += w.adoptedLost
	if err != nil {
		slog.Warn("Removing a cgroup from the watch map failed", "cgroup", w.cgroup, "error", err)
	}
	r := w.tree.Result()
	return &Report{Result: r, Lost: lost, Incomplete: incomplete || err != nil || lost > 0 || r.Overflow,
		Notes: w.notes, Units: units}
}

// adoptedOf answers the adopted op: the watch's proven cgroups once the
// events already submitted are read. The asking connection takes the watch
// over, as a daemon that restarted while a unit runs keeps asking.
func (s *Server) adoptedOf(ctx context.Context, conn uint64, uid uint32, id string) ([]Unit, error) {
	s.mu.Lock()
	w := s.watches[id]
	s.mu.Unlock()
	if w == nil || w.uid != uid {
		return nil, fmt.Errorf("%w: no watch %q of yours", ErrNoWatch, id)
	}
	s.drain(ctx)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.watches[id] != w {
		return nil, fmt.Errorf("%w: no watch %q of yours", ErrNoWatch, id)
	}
	w.owner, w.orphaned = conn, time.Time{}
	return s.unitsOf(w), nil
}

// unitsOf lists the cgroups proven to belong to w, by path. s.mu is held.
func (s *Server) unitsOf(w *watch) []Unit {
	var out []Unit
	for _, a := range s.adopt {
		if a.w == w {
			out = append(out, Unit{Cgroup: a.path, ID: a.id})
		}
	}
	slices.SortFunc(out, func(x, y Unit) int { return strings.Compare(x.Cgroup, y.Cgroup) })
	return out
}

// ActiveWatches is how many watches the service keeps for commands.
func (s *Server) ActiveWatches() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.watches)
}

// Serve accepts connections on ln until ctx ends, and then returns ctx's
// error. The peer's user comes from SO_PEERCRED.
func (s *Server) Serve(ctx context.Context, ln *net.UnixListener) error {
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	for {
		conn, err := ln.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		uid, err := peerUID(conn)
		if err != nil {
			slog.Warn("Refusing a connection without peer credentials", "error", err)
			_ = conn.Close()
			continue
		}
		go s.ServeConn(ctx, conn, uid)
	}
}

func peerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *unix.Ucred
	var cerr error
	if err := raw.Control(func(fd uintptr) {
		cred, cerr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if cerr != nil {
		return 0, cerr
	}
	return cred.Uid, nil
}

// ServeConn serves one client whose user is uid until it hangs up. Its
// watches then stay for OrphanTTL.
func (s *Server) ServeConn(ctx context.Context, conn net.Conn, uid uint32) {
	s.mu.Lock()
	s.conns++
	id := s.conns
	s.mu.Unlock()
	defer func() {
		_ = conn.Close()
		now := time.Now()
		s.mu.Lock()
		for _, w := range s.watches {
			if w.owner == id {
				w.owner, w.orphaned = 0, now
			}
		}
		s.mu.Unlock()
	}()
	rd := bufio.NewReaderSize(conn, 4096)
	for {
		line, err := readLine(rd)
		if err != nil {
			return
		}
		var req Request
		var resp Response
		if err := json.Unmarshal(line, &req); err != nil {
			resp = Response{Error: "bad request: " + err.Error()}
		} else {
			resp = s.answer(ctx, id, uid, req)
		}
		b, err := json.Marshal(resp)
		if err != nil {
			return
		}
		if _, err := conn.Write(append(b, '\n')); err != nil {
			return
		}
	}
}

func (s *Server) answer(ctx context.Context, conn uint64, uid uint32, req Request) Response {
	fail := func(err error) Response {
		r := Response{Error: err.Error()}
		switch {
		case errors.Is(err, ErrNoWatch):
			r.Code = codeNoWatch
		case errors.Is(err, ErrRefused):
			r.Code = codeRefused
		case errors.Is(err, ErrUnavailable):
			r.Code = codeUnavailable
		}
		return r
	}
	switch req.Op {
	case "hello":
		return Response{OK: true, Version: ProtocolVersion, Server: s.o.Version, Mode: s.Mode(), Reason: s.o.Unavailable}
	case "watch":
		id, err := s.startWatch(conn, uid, req.Cgroup)
		if err != nil {
			return fail(err)
		}
		return Response{OK: true, ID: id}
	case "unwatch":
		r, err := s.endWatch(ctx, uid, req.ID, req.Retain)
		if err != nil {
			return fail(err)
		}
		return Response{OK: true, Report: r}
	case "adopted":
		u, err := s.adoptedOf(ctx, conn, uid, req.ID)
		if err != nil {
			return fail(err)
		}
		return Response{OK: true, Units: u}
	case "stats":
		s.mu.Lock()
		n := 0
		for _, w := range s.watches {
			if w.uid == uid {
				n++
			}
		}
		s.mu.Unlock()
		return Response{OK: true, Mode: s.Mode(), Watches: n}
	}
	return fail(fmt.Errorf("unknown op %q", req.Op))
}
