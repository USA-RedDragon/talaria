// Package executor runs one bash command per request in its own process
// tree (a process group, or a Job Object on Windows), streams merged stdout
// and stderr, and kills the tree on request.
package executor

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/USA-RedDragon/talaria/internal/fstrack"
	"github.com/USA-RedDragon/talaria/internal/proctree"
	"github.com/USA-RedDragon/talaria/protocol"
)

// KillGrace is how long a killed process group gets after SIGTERM before
// SIGKILL.
const KillGrace = 2 * time.Second

// TimeoutGrace is added to a request's timeout before the device kills the
// command itself. The server enforces the real timeout; this only stops a
// command whose server went away.
const TimeoutGrace = 10 * time.Second

// ExitKilled is the exit code reported for a killed command, the same code
// Hermes uses for an interrupted command.
const ExitKilled = protocol.ExitKilled

// DefaultSlots and DefaultSlotSize are the pool the daemon keeps.
const (
	DefaultSlots    = 4
	DefaultSlotSize = 1 << 20
)

// Request is one command to run.
type Request struct {
	Cmd         string
	Cwd         string
	Login       bool
	Timeout     time.Duration
	Stdin       *string
	StreamStdin bool
	Env         []string
	// Argv, when set, builds the command line instead of <shell> [-l] -c
	// <cmd>, as for a Windows shell (internal/winshell).
	Argv func(cmd string, login bool, cwd string) []string
	// Scope, when set, runs the command in a systemd scope of its own.
	Scope *Scope
	// LateTrace lets the file tracking report wait: when processes of the
	// command's scope outlive the command (a background job), the Result
	// has no Trace and Late delivers it once the scope is empty.
	LateTrace  bool
	LateDevice string
	// Owner is who started the command, as the plugin said. It is kept
	// with the command's scope, so that it is known for as long as any
	// process of the scope runs, across restarts of the daemon.
	Owner Owner
}

// Owner is the chat, the agent (a subagent's id, or the chat's own key) and
// the session that started a command. All three are empty when the plugin
// did not say.
type Owner struct {
	Chat    string `json:"chat,omitempty"`
	By      string `json:"by,omitempty"`
	Session string `json:"session,omitempty"`
}

// PidOwner is what Owners reports for one process: the talaria command
// scope its cgroup names (empty when it is in none) and that command's
// recorded Owner (empty when none was recorded).
type PidOwner struct {
	Unit string
	Owner
}

// Result is how a command ended.
type Result struct {
	Code   int
	Killed bool
	// Signal ended the shell; 0 when it exited.
	Signal syscall.Signal
	// OOM is true when the command's scope used more than its memory cap
	// and the kernel's OOM killer killed a process in it. MemoryMax is
	// that cap in bytes.
	OOM       bool
	MemoryMax int64
	// Note says what went wrong when the device could not learn how the
	// command ended.
	Note string
	// Trace is what the file tracking service saw the command create,
	// when a Spool with a Tracer ran it and the service answered.
	Trace *fstrack.Report
	// Late, with LateTrace, receives the report once the processes that
	// outlived the command ended; it then closes. Nil when Trace is set or
	// the command was not traced.
	Late      <-chan *fstrack.Report
	LateWatch *LateWatch
}

type LateWatch struct {
	Device string `json:"device"`
	Watch  string `json:"watch"`
	Cgroup string `json:"cgroup"`
	Cwd    string `json:"cwd"`
	Holder int    `json:"holder"`
	Owner  Owner  `json:"owner,omitempty"`
}

func (p *Process) ForgetLateWatch() { p.spooled.forgetLateWatch() }

// Process is a running command.
type Process struct {
	done     chan struct{}
	stdin    io.WriteCloser
	killOnce sync.Once
	mu       sync.Mutex
	killed   bool
	result   Result
	// timer kills the command at its timeout plus TimeoutGrace; nil
	// without a timeout or after Detach.
	timer *time.Timer
	pid   int
	// terminate and hardKill signal the command's process tree, and
	// releaseTree lets go of it.
	terminate, hardKill func() error
	releaseTree         func()
	// scope and unit are the systemd scope the command runs in, if any.
	scope *Scope
	unit  string
	// spooled is set for a command that a holder process runs, so that it
	// outlives the daemon (spool_unix.go).
	spooled *spooled
}

// Start runs req with shell. Output chunks go to out from one goroutine, in
// order, until Wait returns.
func Start(shell string, req Request, out func([]byte)) (*Process, error) {
	return start(shell, req, out, TimeoutGrace)
}

func start(shell string, req Request, out func([]byte), grace time.Duration) (*Process, error) {
	return startOwned(shell, req, out, grace, nil)
}

func startOwned(shell string, req Request, out func([]byte), grace time.Duration, recordOwner func(string, Owner)) (*Process, error) {
	argv := []string{shell}
	if req.Login {
		argv = append(argv, "-l")
	}
	argv = append(argv, "-c", req.Cmd)
	if req.Argv != nil {
		argv = req.Argv(req.Cmd, req.Login, req.Cwd)
	}
	unit := ""
	if req.Scope != nil {
		unit = scopeUnit()
		argv = req.Scope.argv(unit, argv)
	}
	// No context kills the command: Kill stops its process group.
	path, err := exec.LookPath(argv[0])
	if err != nil {
		return nil, err
	}
	cmd := &exec.Cmd{Path: path, Args: argv}
	cmd.Dir = req.Cwd
	cmd.Env = req.Env
	proctree.Prepare(cmd)

	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	var stdin io.WriteCloser
	if req.StreamStdin {
		stdin, err = cmd.StdinPipe()
		if err != nil {
			_ = pr.Close()
			_ = pw.Close()
			return nil, err
		}
	} else if req.Stdin != nil {
		cmd.Stdin = strings.NewReader(*req.Stdin)
	}
	if recordOwner != nil {
		recordOwner(unit, req.Owner)
	}
	if err := cmd.Start(); err != nil {
		_ = pr.Close()
		_ = pw.Close()
		return nil, err
	}
	_ = pw.Close()
	tree, err := proctree.Attach(cmd)
	if err != nil {
		_ = cmd.Wait()
		_ = pr.Close()
		return nil, err
	}

	p := &Process{done: make(chan struct{}), stdin: stdin, scope: req.Scope, unit: unit, pid: cmd.Process.Pid,
		terminate: tree.Terminate, hardKill: tree.Kill, releaseTree: tree.Release}
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buf := make([]byte, 32*1024)
		for {
			n, err := pr.Read(buf)
			if n > 0 {
				out(append([]byte(nil), buf[:n]...))
			}
			if err != nil {
				return
			}
		}
	}()

	if req.Timeout > 0 {
		p.mu.Lock()
		p.timer = time.AfterFunc(req.Timeout+grace, p.Kill)
		p.mu.Unlock()
	}

	go func() {
		err := cmd.Wait()
		p.Detach()
		p.mu.Lock()
		killed := p.killed
		p.mu.Unlock()
		if !killed {
			// Processes the command left running keep running, as a
			// process group's members outlive its leader.
			p.releaseTree()
		}
		// Background children may keep the pipe open; do not wait for them
		// longer than a moment once bash itself has exited.
		select {
		case <-readDone:
		case <-time.After(500 * time.Millisecond):
			_ = pr.Close()
			<-readDone
		}
		_ = pr.Close()
		p.mu.Lock()
		res := Result{Code: exitCode(err), Signal: signalOf(err)}
		// A kill that lost the race to a natural exit keeps the real exit code.
		res.Killed = p.killed && proctree.Killed(err)
		p.mu.Unlock()
		if res.Killed {
			res.Code = ExitKilled
		} else if p.scope != nil && res.Signal != 0 && p.scope.oomKilled(p.unit) {
			res.OOM, res.MemoryMax = true, p.scope.MemoryMax
		}
		p.mu.Lock()
		p.result = res
		p.mu.Unlock()
		close(p.done)
	}()
	return p, nil
}

// Stdin is the input pipe for a streaming request, closed when the child exits.
func (p *Process) Stdin() io.WriteCloser { return p.stdin }

func exitCode(err error) int {
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return 128 + int(ws.Signal())
		}
		return ee.ExitCode()
	}
	return 1
}

func signalOf(err error) syscall.Signal {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			return ws.Signal()
		}
	}
	return 0
}

// Kill sends SIGTERM to the process tree, then SIGKILL after KillGrace. On
// Windows both end the whole tree at once.
func (p *Process) Kill() {
	p.killOnce.Do(func() {
		p.mu.Lock()
		p.killed = true
		p.mu.Unlock()
		if s := p.spooled; s != nil {
			s.markKilled()
		}
		_ = p.terminate()
		go func() {
			select {
			case <-p.done:
			case <-time.After(KillGrace):
			}
			_ = p.hardKill()
			p.releaseTree()
		}()
	})
}

// Detach stops the device's own timeout: the command then runs until it
// exits or is killed.
func (p *Process) Detach() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
		if s := p.spooled; s != nil {
			s.setDeadline(time.Time{})
		}
	}
}

// Pid returns the process id of the shell, which is also its process
// group id on Unix.
func (p *Process) Pid() int {
	return p.pid
}

// ErrReleased is Wait's error after Release: the command runs on, and the
// next daemon adopts it.
var ErrReleased = errors.New("the command was released to the next daemon")

// Wait blocks until the command exits, Release lets go of it, or ctx ends.
func (p *Process) Wait(ctx context.Context) (Result, error) {
	var released <-chan struct{}
	if p.spooled != nil {
		released = p.spooled.released
	}
	select {
	case <-p.done:
		p.mu.Lock()
		defer p.mu.Unlock()
		return p.result, nil
	case <-released:
		return Result{}, ErrReleased
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
}

// Durable reports whether the command outlives the daemon: a holder
// process runs it and keeps its output and exit in the spool.
func (p *Process) Durable() bool { return p.spooled != nil }

// Release lets go of a durable command without stopping it: its output is
// no longer read and its timeout no longer applies here, and Wait returns
// ErrReleased. The next daemon adopts it from the spool. It does nothing
// for a command that is not durable.
func (p *Process) Release() {
	if p.spooled == nil {
		return
	}
	p.mu.Lock()
	if p.timer != nil {
		p.timer.Stop()
		p.timer = nil
	}
	p.mu.Unlock()
	p.spooled.release()
}

// Confirm records that the plugin has every output byte up to file bytes
// of the command's spool file, which were wire bytes on the exec leg, so
// that the next daemon resends only what comes after. The spool may then
// free the confirmed part of the file. It does nothing for a command that
// is not durable.
func (p *Process) Confirm(file, wire int64) {
	if p.spooled != nil {
		p.spooled.confirm(file, wire)
	}
}

// Forget removes a durable command's spool entry once it has ended: at
// once when it already has, else when it does. The daemon calls it when it
// no longer keeps the command for the plugin.
func (p *Process) Forget() {
	if p.spooled != nil {
		p.spooled.forget()
	}
}
