//go:build unix

package executor

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/USA-RedDragon/talaria/internal/filelock"
	"github.com/USA-RedDragon/talaria/internal/fstrack"
)

// A spooled command runs under a holder process (holder_unix.go), not as a
// child of the daemon. The holder writes the command's output to a file
// and its exit status to another, in a directory of its own in the spool,
// so the command keeps running and nothing it writes is lost when the
// daemon stops; the next daemon adopts it from the directory.
//
// Files in a command's directory:
//
//	spec.json   what to run; the daemon writes it before it starts the holder
//	state.json  what the plugin confirmed, the deadline, a kill; the daemon
//	stdin       the request's stdin, when it has one
//	lock        the holder holds a lock on it while it runs
//	pid         "<holder pid> <shell pid>"; the holder writes it once the shell runs
//	out         the command's stdout and stderr; the holder appends to it
//	exit.json   how the shell ended; the holder writes it after the last output
//	holder.log  what went wrong in the holder, if anything
//	trace       the file tracking watch of the command's cgroup, if any
const (
	specFile      = "spec.json"
	stateFile     = "state.json"
	stdinFile     = "stdin"
	lockFile      = "lock"
	pidFile       = "pid"
	outFile       = "out"
	exitFile      = "exit.json"
	holderLog     = "holder.log"
	traceFile     = "trace"
	lateWatchFile = "late-watch.json"
	spoolV        = 1
	holderWait    = 30 * time.Second
)

// Poll intervals of a spooled command's output file: pollFirst after new
// output, doubling to pollLongest while it is quiet. liveCheck is how
// often a quiet command's holder is checked.
const (
	pollFirst   = 5 * time.Millisecond
	pollLongest = 100 * time.Millisecond
	liveCheck   = time.Second
)

// holdSpec is spec.json.
type holdSpec struct {
	V     int      `json:"v"`
	ID    string   `json:"id"`
	Argv  []string `json:"argv"`
	Cwd   string   `json:"cwd"`
	Stdin bool     `json:"stdin,omitempty"`
	Unit  string   `json:"unit,omitempty"`
	// Gate makes the holder report its cgroup and wait for the daemon's
	// go before it starts the shell, so the daemon can register the
	// cgroup with the file tracking service first.
	Gate bool `json:"gate,omitempty"`
	// Owner is who started the command (also kept in the owners directory, which outlives this one).
	Owner Owner `json:"owner,omitempty"`
}

// holdState is state.json.
type holdState struct {
	// File and Wire are the confirmed point: the plugin has the
	// command's output up to byte File of out, which was byte Wire on
	// the exec leg.
	File int64 `json:"file"`
	Wire int64 `json:"wire"`
	// Deadline is when the device kills the command, in Unix
	// nanoseconds; 0 for none.
	Deadline int64 `json:"deadline,omitempty"`
	Killed   bool  `json:"killed,omitempty"`
}

// holdExit is exit.json.
type holdExit struct {
	// Code is the exit status, or -1 when Signal ended the shell.
	Code   int `json:"code"`
	Signal int `json:"signal,omitempty"`
}

// Spool runs commands under holder processes in Dir, and adopts the ones
// an earlier daemon left there.
type Spool struct {
	// Dir is the spool directory. Each command gets a directory in it.
	Dir string
	// Holder is the command line of the holder program, to which the
	// command's directory is added (HolderArgs).
	Holder []string
	// Scope, when set, runs each holder and its command in a systemd
	// scope of its own.
	Scope *Scope
	// Tracer, when set with Scope, watches each command's scope from
	// before the shell starts until it ends, and its report goes in the
	// Result. Without a scope of its own a command is not traced: its
	// cgroup would be the daemon's.
	Tracer Tracer
	// Busy, for tests, replaces the look at the scope's processes.
	Busy func(cg string, holder int) bool
	// ProcRoot, for tests, replaces /proc in Owners.
	ProcRoot string
	// CgroupRoot, for tests, replaces /sys/fs/cgroup in the unit owner
	// records.
	CgroupRoot string

	ownersSwept atomic.Int64
	// pool is the set of reserved slots (reserve_unix.go).
	pool reserved
}

// NewSpool returns the spool in dir, created with mode 0700, whose holder
// runs as exe.
func NewSpool(dir, exe string, scope *Scope) (*Spool, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Spool{Dir: dir, Holder: HolderArgs(exe), Scope: scope}, nil
}

// spooled is the spool side of a Process.
type spooled struct {
	dir    string
	scope  *Scope
	unit   string
	tracer Tracer
	// trace is the id of the command's file tracking watch, and cg the
	// cgroup it watches.
	trace, cg string
	// late: the report may wait for the scope's survivors and for the
	// units the command started (systemd-run --user).
	late      bool
	lateWatch *LateWatch
	busy      func(cg string, holder int) bool
	// sp keeps the owner records; owner is who started the command.
	sp       *Spool
	owner    Owner
	recorded map[uint64]bool

	mu        sync.Mutex
	state     holdState
	forgotten bool
	ended     bool

	released    chan struct{}
	releaseOnce sync.Once
}

func newDirName() string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Start runs req for the command id under a new holder, like Start, with
// the command's output going to out from one goroutine in order.
func (sp *Spool) Start(id, shell string, req Request, out func([]byte)) (*Process, error) {
	return sp.start(id, shell, req, out, TimeoutGrace)
}

func (sp *Spool) recordCommandOwner(unit string, owner Owner) {
	if unit == "" || owner == (Owner{}) {
		return
	}
	if err := sp.RecordOwner(unit, owner); err != nil {
		slog.Warn("Could not record the owner of a command", "unit", unit, "error", err)
	}
	sp.sweepOwners()
}

func (sp *Spool) start(id, shell string, req Request, out func([]byte), grace time.Duration) (*Process, error) {
	if req.StreamStdin {
		req.Scope = sp.Scope
		return startOwned(shell, req, out, grace, sp.recordCommandOwner)
	}
	argv := []string{shell}
	if req.Login {
		argv = append(argv, "-l")
	}
	argv = append(argv, "-c", req.Cmd)
	if req.Argv != nil {
		argv = req.Argv(req.Cmd, req.Login, req.Cwd)
	}
	if _, err := exec.LookPath(argv[0]); err != nil {
		return nil, err
	}
	dir, err := sp.makeCommandDir()
	if err != nil {
		return nil, err
	}
	fail := func(err error) (*Process, error) {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	unit := ""
	if sp.Scope != nil {
		unit = scopeUnit()
	}
	spec := holdSpec{V: spoolV, ID: id, Argv: argv, Cwd: req.Cwd, Stdin: req.Stdin != nil, Unit: unit, Gate: sp.Tracer != nil && unit != "", Owner: req.Owner}
	sp.recordCommandOwner(unit, req.Owner)
	if req.Stdin != nil {
		if err := writeFileSpace(filepath.Join(dir, stdinFile), []byte(*req.Stdin), 0o600); err != nil {
			return fail(err)
		}
	}
	var st holdState
	if req.Timeout > 0 {
		st.Deadline = time.Now().Add(req.Timeout + grace).UnixNano()
	}
	if err := writeJSONFile(filepath.Join(dir, stateFile), st); err != nil {
		return fail(err)
	}
	if err := writeJSONFile(filepath.Join(dir, specFile), spec); err != nil {
		return fail(err)
	}

	hargv := append(append([]string(nil), sp.Holder...), dir)
	if sp.Scope != nil {
		// Not PartOf the daemon's service: its stop or restart must not
		// stop the command.
		sc := *sp.Scope
		sc.PartOf = ""
		hargv = sc.argv(unit, hargv)
	}
	path, err := exec.LookPath(hargv[0])
	if err != nil {
		return fail(err)
	}
	// The holder starts a session of its own, so that neither a signal to
	// the daemon's process group nor the end of the daemon's session
	// reaches it.
	hc := &exec.Cmd{Path: path, Args: hargv, Env: req.Env, Dir: dir, SysProcAttr: &syscall.SysProcAttr{Setsid: true}}
	pr, err := hc.StdoutPipe()
	if err != nil {
		return fail(err)
	}
	var gate *os.File
	if spec.Gate {
		gr, gw, err := os.Pipe()
		if err != nil {
			return fail(err)
		}
		hc.Stdin, gate = gr, gw
		defer gr.Close()
		defer gw.Close()
	}
	if err := hc.Start(); err != nil {
		return fail(err)
	}
	// The daemon reaps the holder while it runs; after a restart the
	// service manager or init does.
	go func() { _ = hc.Wait() }()
	pid, trace, cg, err := sp.handshake(pr, gate, dir)
	_ = pr.Close()
	if err != nil {
		if trace != "" {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, _ = sp.Tracer.Finish(ctx, trace)
			}()
		}
		if log, _ := os.ReadFile(filepath.Join(dir, holderLog)); len(log) > 0 {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(log)))
		}
		if hc.Process != nil {
			_ = hc.Process.Kill()
		}
		return fail(err)
	}
	s := &spooled{dir: dir, scope: sp.Scope, unit: unit, tracer: sp.Tracer, trace: trace, cg: cg, late: req.LateTrace, busy: sp.Busy, state: st,
		sp: sp, owner: req.Owner, released: make(chan struct{})}
	if trace != "" && req.LateDevice != "" {
		w := LateWatch{Device: req.LateDevice, Watch: trace, Cgroup: cg, Cwd: req.Cwd, Holder: holderPID(dir), Owner: req.Owner}
		if err := writeJSONFile(filepath.Join(dir, lateWatchFile), w); err != nil {
			slog.Warn("Could not checkpoint the command's late watch", "id", id, "error", err)
			s.late = false
		} else {
			s.lateWatch = &w
		}
	}
	return s.run(pid, 0, out), nil
}

// watchTimeout bounds the registration of a command's cgroup; the command
// runs untraced when the service does not answer in time.
const watchTimeout = 5 * time.Second

// handshake reads the holder's lines: with a gate first its cgroup, which
// it registers with the Tracer before it lets the holder go on, then the
// shell's pid. It returns the pid and the watch's id, "" when the command
// is not traced.
func (sp *Spool) handshake(r io.Reader, gate *os.File, dir string) (int, string, string, error) {
	lines := make(chan line, 2)
	go func() {
		br := bufio.NewReader(r)
		for range 2 {
			s, err := br.ReadString('\n')
			lines <- line{s, err}
			if err != nil {
				return
			}
		}
	}()
	deadline := time.After(holderWait)
	next := func() (line, bool) {
		select {
		case l := <-lines:
			return l, true
		case <-deadline:
			return line{}, false
		}
	}
	l, ok := next()
	trace, watched := "", ""
	if cg, isGate := strings.CutPrefix(strings.TrimSpace(l.s), "cg "); ok && isGate {
		if cg != "-" {
			ctx, cancel := context.WithTimeout(context.Background(), watchTimeout)
			id, err := sp.Tracer.Watch(ctx, cg)
			cancel()
			if err != nil {
				slog.Debug("Command runs without file tracking", "cgroup", cg, "error", err)
			} else if err := os.WriteFile(filepath.Join(dir, traceFile), []byte(id), 0o600); err != nil {
				slog.Warn("Could not record the file tracking watch", "dir", dir, "error", err)
			} else {
				trace, watched = id, cg
			}
		}
		_, _ = gate.WriteString("go\n")
		l, ok = next()
	}
	if gate != nil {
		_ = gate.Close()
	}
	if !ok {
		return 0, trace, watched, fmt.Errorf("the command holder did not start the command within %s", holderWait)
	}
	pid, err := parseHandshake(l)
	return pid, trace, watched, err
}

type line struct {
	s   string
	err error
}

// parseHandshake reads the shell's pid that the holder writes to its
// stdout once the shell runs, or the error it writes instead.
func parseHandshake(l line) (int, error) {
	s := strings.TrimSpace(l.s)
	if msg, ok := strings.CutPrefix(s, "err "); ok {
		return 0, errors.New(msg)
	}
	pid, err := strconv.Atoi(s)
	if err != nil || pid <= 0 {
		if l.err != nil {
			return 0, fmt.Errorf("the command holder ended before the command started: %w", l.err)
		}
		return 0, fmt.Errorf("the command holder said %q", s)
	}
	return pid, nil
}

// Adoptable is a command an earlier daemon left in the spool.
type Adoptable struct {
	// ID is the plugin's request id.
	ID string
	// File and Wire are the confirmed point (holdState).
	File, Wire int64
	dir        string
	pid        int
	state      holdState
	unit       string
	owner      Owner
}

// Adoptable lists the commands in the spool that a holder still runs or
// that ended without the plugin confirming their exit. It removes every
// directory that holds no such command.
func (sp *Spool) Adoptable() []Adoptable {
	entries, err := os.ReadDir(sp.Dir)
	if err != nil {
		slog.Warn("Could not read the command spool", "dir", sp.Dir, "error", err)
		return nil
	}
	var out []Adoptable
	for _, e := range entries {
		dir := filepath.Join(sp.Dir, e.Name())
		if !e.IsDir() || e.Name() == reserveDir {
			continue
		}
		a, ok := loadAdoptable(dir)
		if !ok {
			if holderAlive(dir) {
				slog.Warn("Leaving a spool entry whose holder runs but is not ready", "dir", dir)
				continue
			}
			_ = os.RemoveAll(dir)
			continue
		}
		out = append(out, a)
	}
	return out
}

func loadAdoptable(dir string) (Adoptable, bool) {
	var spec holdSpec
	if readJSONFile(filepath.Join(dir, specFile), &spec) != nil || spec.V != spoolV || spec.ID == "" {
		return Adoptable{}, false
	}
	var st holdState
	if readJSONFile(filepath.Join(dir, stateFile), &st) != nil {
		return Adoptable{}, false
	}
	data, err := os.ReadFile(filepath.Join(dir, pidFile))
	if err != nil {
		return Adoptable{}, false
	}
	f := strings.Fields(string(data))
	if len(f) != 2 {
		return Adoptable{}, false
	}
	pid, err := strconv.Atoi(f[1])
	if err != nil || pid <= 0 {
		return Adoptable{}, false
	}
	return Adoptable{ID: spec.ID, File: st.File, Wire: st.Wire, dir: dir, pid: pid, state: st, unit: spec.Unit, owner: spec.Owner}, true
}

// Adopt takes over a command from Adoptable: its output from the
// confirmed point on goes to out, from one goroutine in order, and its
// deadline applies again.
func (sp *Spool) Adopt(a Adoptable, out func([]byte)) *Process {
	s := &spooled{dir: a.dir, scope: sp.Scope, unit: a.unit, tracer: sp.Tracer, state: a.state, sp: sp, owner: a.owner,
		released: make(chan struct{})}
	if id, err := os.ReadFile(filepath.Join(a.dir, traceFile)); err == nil && sp.Tracer != nil {
		s.trace = strings.TrimSpace(string(id))
	}
	var w LateWatch
	if readJSONFile(filepath.Join(a.dir, lateWatchFile), &w) == nil && w.Watch != "" && w.Device != "" {
		s.lateWatch = &w
	}
	if sp.Scope == nil {
		s.unit = ""
	}
	p := s.run(a.pid, a.File, out)
	if a.state.Killed {
		// The daemon that killed it may have stopped before its SIGKILL.
		p.Kill()
	}
	return p
}

// Lock takes the spool for this daemon, waiting up to timeout for a
// daemon that is stopping to let go of it. The returned function lets go.
// Two daemons never share a spool: each would adopt the other's commands.
func (sp *Spool) Lock(timeout time.Duration) (func(), error) {
	f, err := os.OpenFile(filepath.Join(sp.Dir, "daemon.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(timeout)
	for {
		err := filelock.TryLock(f, filelock.Exclusive)
		if err == nil {
			return func() { _ = f.Close() }, nil
		}
		if !errors.Is(err, filelock.ErrLocked) || time.Now().After(deadline) {
			_ = f.Close()
			if errors.Is(err, filelock.ErrLocked) {
				return nil, fmt.Errorf("another talaria run uses the command spool %s", sp.Dir)
			}
			return nil, err
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// run builds the Process of a spooled command whose shell is pid and
// tails its output file from byte from.
func (s *spooled) run(pid int, from int64, out func([]byte)) *Process {
	p := &Process{done: make(chan struct{}), pid: pid, scope: s.scope, unit: s.unit, spooled: s,
		terminate:   func() error { return s.signal(pid, syscall.SIGTERM) },
		hardKill:    func() error { return s.signal(pid, syscall.SIGKILL) },
		releaseTree: func() {},
	}
	if s.state.Deadline > 0 {
		left := time.Until(time.Unix(0, s.state.Deadline))
		p.timer = time.AfterFunc(max(left, 0), p.Kill)
	}
	go s.tail(p, from, out)
	return p
}

// signal sends sig to the shell's process group while the shell has not
// ended and its holder runs. The holder has not reaped the shell before
// it writes the exit, so the group id cannot belong to another process
// then; without the holder (after a reboot, or a holder that was killed)
// it may, and nothing is sent.
func (s *spooled) signal(pgid int, sig syscall.Signal) error {
	if _, err := os.Stat(filepath.Join(s.dir, exitFile)); err == nil {
		return nil
	}
	if !holderAlive(s.dir) {
		return nil
	}
	return syscall.Kill(-pgid, sig)
}

func (s *spooled) markKilled() {
	s.mu.Lock()
	s.state.Killed = true
	st := s.state
	s.mu.Unlock()
	s.save(st)
}

func (s *spooled) setDeadline(t time.Time) {
	s.mu.Lock()
	s.state.Deadline = 0
	if !t.IsZero() {
		s.state.Deadline = t.UnixNano()
	}
	st := s.state
	s.mu.Unlock()
	s.save(st)
}

func (s *spooled) confirm(file, wire int64) {
	s.mu.Lock()
	if file <= s.state.File {
		s.mu.Unlock()
		return
	}
	s.state.File, s.state.Wire = file, wire
	st := s.state
	s.mu.Unlock()
	s.save(st)
	punchHole(filepath.Join(s.dir, outFile), file)
}

func (s *spooled) save(st holdState) {
	s.mu.Lock()
	gone := s.forgotten && s.ended
	s.mu.Unlock()
	if gone {
		return
	}
	if err := writeJSONFile(filepath.Join(s.dir, stateFile), st); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("Could not save a command's spool state", "dir", s.dir, "error", err)
	}
}

func (s *spooled) release() { s.releaseOnce.Do(func() { close(s.released) }) }

func (s *spooled) forget() {
	s.mu.Lock()
	s.forgotten = true
	ended := s.ended
	s.mu.Unlock()
	if ended {
		_ = os.RemoveAll(s.dir)
	}
}

func (s *spooled) isReleased() bool {
	select {
	case <-s.released:
		return true
	default:
		return false
	}
}

// tail reads the output file from byte from and sends what it reads to
// out until the holder records the exit, then sets the result.
func (s *spooled) tail(p *Process, from int64, out func([]byte)) {
	f, err := os.Open(filepath.Join(s.dir, outFile))
	if err != nil {
		s.end(p, Result{Code: 128 + int(syscall.SIGKILL), Signal: syscall.SIGKILL,
			Note: "the command's output file is gone: " + err.Error()})
		return
	}
	defer f.Close()
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		slog.Warn("Could not seek in a command's output file", "dir", s.dir, "error", err)
	}
	buf := make([]byte, 32*1024)
	drain := func() {
		for {
			n, err := f.Read(buf)
			if n > 0 {
				out(append([]byte(nil), buf[:n]...))
			}
			if err != nil || n == 0 {
				return
			}
		}
	}
	wait := pollFirst
	lastCheck := time.Now()
	for {
		if s.isReleased() {
			return
		}
		n, _ := f.Read(buf)
		if n > 0 {
			out(append([]byte(nil), buf[:n]...))
			wait = pollFirst
			continue
		}
		if ex, ok := readExit(s.dir); ok {
			drain()
			s.end(p, s.result(p, ex))
			return
		}
		if time.Since(lastCheck) >= liveCheck {
			lastCheck = time.Now()
			if !holderAlive(s.dir) {
				// The holder may have written the exit just before it
				// ended.
				if ex, ok := readExit(s.dir); ok {
					drain()
					s.end(p, s.result(p, ex))
					return
				}
				drain()
				res := Result{Code: 128 + int(syscall.SIGKILL), Signal: syscall.SIGKILL,
					Note: "the process that held the command ended without recording how the command ended"}
				p.mu.Lock()
				killed := p.killed
				p.mu.Unlock()
				if killed {
					res = Result{Code: ExitKilled, Killed: true, Signal: syscall.SIGKILL}
				} else if s.scope != nil && s.unit != "" && s.scope.oomKilled(s.unit) {
					res.OOM, res.MemoryMax, res.Note = true, s.scope.MemoryMax, ""
				}
				s.end(p, res)
				return
			}
		}
		select {
		case <-s.released:
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, pollLongest)
	}
}

// result turns the holder's record of the exit into a Result.
func (s *spooled) result(p *Process, ex holdExit) Result {
	res := Result{Code: ex.Code}
	if ex.Signal != 0 {
		res.Signal = syscall.Signal(ex.Signal)
		res.Code = 128 + ex.Signal
	}
	p.mu.Lock()
	killed := p.killed
	p.mu.Unlock()
	if killed && (res.Signal != 0 || res.Code == 128+int(syscall.SIGTERM)) {
		res.Killed, res.Code = true, ExitKilled
	} else if s.scope != nil && s.unit != "" && res.Signal != 0 && s.scope.oomKilled(s.unit) {
		res.OOM, res.MemoryMax = true, s.scope.MemoryMax
	}
	return res
}

// lateMax is how long the watch of a command waits for the processes that
// outlived it.
const lateMax = 24 * time.Hour

// lateEvery is how often the scope is looked at while it holds survivors.
const lateEvery = 2 * time.Second

func holderPID(dir string) int {
	holder := 0
	if b, err := os.ReadFile(filepath.Join(dir, pidFile)); err == nil {
		if f := strings.Fields(string(b)); len(f) > 0 {
			holder, _ = strconv.Atoi(f[0])
		}
	}
	return holder
}

func (s *spooled) survivors() bool { return s.scopeBusy(holderPID(s.dir)) }

func (s *spooled) scopeBusy(holder int) bool {
	if s.busy != nil {
		return s.busy(s.cg, holder)
	}
	return cgroupBusy(s.cg, holder)
}

// cgroupBusy reports whether the cgroup cg (as in /proc/<pid>/cgroup), or one
// below it, holds a process other than holder.
func cgroupBusy(cg string, holder int) bool {
	busy := false
	_ = filepath.WalkDir(filepath.Join("/sys/fs/cgroup", cg), func(p string, d os.DirEntry, err error) error {
		if err != nil || !d.IsDir() || busy {
			return nil //nolint:nilerr // a cgroup that went away holds nothing
		}
		b, err := os.ReadFile(filepath.Join(p, "cgroup.procs"))
		if err != nil {
			return nil //nolint:nilerr // see above
		}
		for f := range strings.FieldsSeq(string(b)) {
			if pid, err := strconv.Atoi(f); err == nil && pid != holder {
				busy = true
			}
		}
		return nil
	})
	return busy
}

// adoptedLister is a Tracer that lists the cgroups a watched command
// started outside its scope (fstrack.Tracer.Adopted).
type adoptedLister interface {
	Adopted(ctx context.Context, id string) ([]fstrack.Unit, error)
}

// units asks the tracer for the units the command started outside its own
// scope (a systemd-run --user unit, a container), which the tracer proved
// from the kernel's events, and records each one's owner the first time.
// A tracer that cannot tell gives none.
func (s *spooled) units() []fstrack.Unit {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return s.unitsContext(ctx)
}

func (s *spooled) unitsContext(ctx context.Context) []fstrack.Unit {
	l, ok := s.tracer.(adoptedLister)
	if !ok || s.trace == "" {
		return nil
	}
	us, err := l.Adopted(ctx, s.trace)
	if err != nil {
		slog.Debug("No units of the command from the file tracking service", "error", err)
		return nil
	}
	if s.sp != nil && s.owner != (Owner{}) {
		for _, u := range us {
			if s.recorded[u.ID] {
				continue
			}
			if err := s.sp.RecordUnitOwner(u, s.owner); err != nil {
				slog.Warn("Could not record the owner of a unit a command started", "cgroup", u.Cgroup, "error", err)
				continue
			}
			if s.recorded == nil {
				s.recorded = map[uint64]bool{}
			}
			s.recorded[u.ID] = true
		}
	}
	return us
}

// unitsBusy reports whether one of the units holds a process.
func (s *spooled) unitsBusy(us []fstrack.Unit) bool {
	for _, u := range us {
		if s.busy != nil && s.busy(u.Cgroup, 0) || s.busy == nil && cgroupBusy(u.Cgroup, 0) {
			return true
		}
	}
	return false
}

// running reports whether the command left work behind: a process in its
// scope, or a unit it started that still runs.
func (s *spooled) running() bool {
	return s.survivors() || s.unitsBusy(s.units())
}

// finishLate ends the watch once the scope and the units the command
// started have no process left (or after lateMax) and delivers the report
// on late.
func (s *spooled) finishLate(late chan<- *fstrack.Report, dir string) {
	defer close(late)
	deadline := time.Now().Add(lateMax)
	for s.running() && time.Now().Before(deadline) {
		time.Sleep(lateEvery)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	rep, err := s.tracer.Finish(ctx, s.trace)
	if err != nil {
		slog.Warn("Could not read what the command created", "dir", s.dir, "error", err)
		return
	}
	late <- withoutSpool(rep, dir)
}

func (s *spooled) forgetLateWatch() {
	if s == nil || s.lateWatch == nil {
		return
	}
	for _, name := range []string{traceFile, lateWatchFile} {
		if err := os.Remove(filepath.Join(s.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			slog.Warn("Could not remove the late watch checkpoint", "dir", s.dir, "file", name, "error", err)
			return
		}
	}
}

func (sp *Spool) LateCollector(w LateWatch) func(context.Context, bool) (*fstrack.Report, error) {
	s := spooled{tracer: sp.Tracer, trace: w.Watch, cg: w.Cgroup, busy: sp.Busy, sp: sp, owner: w.Owner}
	finish := s.tracer.Finish
	if retained, ok := s.tracer.(interface {
		FinishRetained(context.Context, string) (*fstrack.Report, error)
	}); ok {
		finish = retained.FinishRetained
	}
	return func(ctx context.Context, force bool) (*fstrack.Report, error) {
		units := s.unitsContext(ctx)
		running := s.scopeBusy(w.Holder) || s.unitsBusy(units)
		if running && !force {
			return nil, nil
		}
		rep, err := finish(ctx, w.Watch)
		if err != nil || rep == nil {
			return nil, err
		}
		r := withoutSpool(rep, sp.Dir)
		r.Incomplete = r.Incomplete || running
		return r, nil
	}
}

func (s *spooled) end(p *Process, res Result) {
	switch {
	case s.lateWatch != nil:
		res.LateWatch = s.lateWatch
	case s.trace != "" && s.tracer != nil && s.late && s.cg != "" && s.running():
		late := make(chan *fstrack.Report, 1)
		res.Late = late
		go s.finishLate(late, filepath.Dir(s.dir))
	case s.trace != "" && s.tracer != nil:
		if !s.late || s.cg == "" {
			s.units() // record the owners of the units it started
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		rep, err := s.tracer.Finish(ctx, s.trace)
		cancel()
		if err != nil {
			slog.Warn("Could not read what the command created", "dir", s.dir, "error", err)
		} else {
			res.Trace = withoutSpool(rep, filepath.Dir(s.dir))
		}
	}
	p.Detach()
	p.mu.Lock()
	p.result = res
	p.mu.Unlock()
	s.mu.Lock()
	s.ended = true
	forgotten := s.forgotten
	s.mu.Unlock()
	if forgotten {
		_ = os.RemoveAll(s.dir)
	}
	close(p.done)
}

func readExit(dir string) (holdExit, bool) {
	var ex holdExit
	if readJSONFile(filepath.Join(dir, exitFile), &ex) != nil {
		return ex, false
	}
	return ex, true
}

// holderAlive reports whether a holder holds the lock of the command in
// dir.
func holderAlive(dir string) bool {
	f, err := os.Open(filepath.Join(dir, lockFile))
	if err != nil {
		return false
	}
	defer f.Close()
	if err := filelock.TryLock(f, filelock.Exclusive); err != nil {
		return errors.Is(err, filelock.ErrLocked)
	}
	_ = filelock.Unlock(f)
	return false
}

func writeJSONFile(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := writeFileSpace(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readJSONFile(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

// withoutSpool drops the paths in the spool folder dir from rep: the
// holder writes them from inside the command's scope.
func withoutSpool(rep *fstrack.Report, dir string) *fstrack.Report {
	in := func(p string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }
	r := *rep
	r.Created = slices.DeleteFunc(slices.Clone(rep.Created), func(t fstrack.Top) bool { return in(t.Path) })
	r.Modified = slices.DeleteFunc(slices.Clone(rep.Modified), func(m fstrack.Modified) bool { return in(m.Path) })
	return &r
}
