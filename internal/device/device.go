// Package device is the exec leg client of the run daemon: it keeps one
// WebSocket to the hub's exec leg open and runs the commands the device
// plugin sends (docs/protocol.md section 4).
package device

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	firefox "github.com/USA-RedDragon/talaria/extension"
	"github.com/USA-RedDragon/talaria/internal/allowlist"
	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/transfer"
	"github.com/USA-RedDragon/talaria/internal/executor"
	"github.com/USA-RedDragon/talaria/internal/fstrack"
	"github.com/USA-RedDragon/talaria/internal/hubapi"
	"github.com/USA-RedDragon/talaria/internal/winshell"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
)

// Errors that stop Run. hubapi.ErrUnauthorized also stops it.
var (
	ErrReplaced           = errors.New("another talaria run with the same token took over this device (close 4409); stop the other daemon or run login again on one of them")
	ErrUnsupportedVersion = errors.New("the server's Talaria and this talaria share no protocol version (close 4426); upgrade Talaria on the server and talaria here")
	ErrWindows            = errors.New("on Windows, talaria needs a shell: set device.shell to git-bash, powershell or wsl")
	ErrUnsupportedOS      = errors.New("the server's Talaria plugin does not serve this device's operating system (close 4427); a Windows device needs a plugin with Windows support on the server")
	ErrNoWelcome          = errors.New("no welcome from the device plugin")
	ErrNoResume           = errors.New("no resume from the device plugin after a version 3 welcome")
)

// SilenceTimeout is how long the exec leg may go without any message from
// the plugin before the device drops it.
const SilenceTimeout = 60 * time.Second

// StableAfter is how long a connection must stay up to reset the backoff.
const StableAfter = 30 * time.Second

// DefaultFastRetry is the default of Options.FastRetry.
const DefaultFastRetry = 60 * time.Second

// Resume defaults.
const (
	DefaultResumeBuffer = 1 << 20
	DefaultMaxGrace     = 10 * time.Minute
)

const (
	writeTimeout = 30 * time.Second
	dialTimeout  = 30 * time.Second
)

// Dialer opens the exec leg. *hubapi.Client is one.
type Dialer interface {
	DialLeg(ctx context.Context, path string) (*websocket.Conn, error)
}

// Browser runs browser operations in the user's browser. *broker.Broker is
// one.
type Browser interface {
	Call(ctx context.Context, op string, args any) (json.RawMessage, error)
	Connected() (broker.Hello, bool)
	// Changed is closed the next time the extension connects or goes away.
	Changed() <-chan struct{}
}

// BrowserOps are the operations the device passes to the browser
// extension. Anything else is refused on the device.
var BrowserOps = map[string]bool{ //nolint:gochecknoglobals // fixed table
	"tabs_list": true, "tab_open": true, "tab_close": true, "navigate": true, "back": true,
	"read_text": true, "snapshot": true, "inspect": true, "click": true, "type": true, "screenshot": true,
	"press": true, "select": true, "hover": true, "scroll": true, "wait": true, "eval": true, "login": true, "check": true, "login_grants": true,
	"lift_limits": true, "upload": true, "download": true, "passkey_grants": true, "passkey_status": true,
}

// Options configure a Client. Zero durations take the protocol defaults.
type Options struct {
	Hub   Dialer
	Allow *allowlist.List
	// Browser serves browser requests. With it the device offers
	// protocol.CapabilityBrowser in hello.
	Browser Browser
	// MCP serves MCP requests for the servers of the device config. With
	// servers the device offers protocol.CapabilityMCP in hello.
	MCP MCP
	// NoFileRead turns off protocol.CapabilityFileRead, which the device
	// otherwise offers in hello.
	NoFileRead bool
	// StartBrowser starts the user's Firefox for a browser_start, when
	// the extension is not connected. Nil turns browser_start off.
	StartBrowser func(ctx context.Context) error
	// Shell runs each command as <shell> -c <cmd>.
	Shell string
	// WinShell, on Windows, runs each command instead of Shell. Hello
	// then names its kind as the shell, and the paths in hello and in
	// exec requests are those of its bash (internal/winshell).
	WinShell *winshell.Shell
	// Scope, when set, runs each command in a systemd scope of its own
	// with a memory cap.
	Scope *executor.Scope
	// Spool, when set, runs each command under a holder process that
	// outlives the daemon, and Run adopts the commands an earlier daemon
	// left in it (docs/protocol.md section 4.7). Without it the commands
	// end with the daemon.
	Spool *executor.Spool
	// TempDir is sent as hello.tmp_dir.
	TempDir string
	// Home is sent as hello.home. Defaults to $HOME.
	Home string
	// Hostname defaults to os.Hostname.
	Hostname      string
	ClientVersion string
	// Env is the environment of every command. Defaults to os.Environ.
	Env        []string
	MinBackoff time.Duration
	MaxBackoff time.Duration
	// FastRetry is how long after a stable leg drops the device retries
	// every MinBackoff instead of backing off, so it is back within about
	// MinBackoff of a gateway handoff or hub restart ending.
	FastRetry time.Duration
	// PingInterval is the interval of both the WebSocket control pings and
	// the application pings.
	PingInterval   time.Duration
	PingTimeout    time.Duration
	HelloTimeout   time.Duration
	SilenceTimeout time.Duration
	StableAfter    time.Duration
	// Now is the clock the silence check reads; nil means time.Now. Tests
	// inject a virtual one so CPU load cannot make a live leg look silent.
	Now func() time.Time
	// ResumeBuffer is the most output bytes per command that the device
	// keeps for a resume (version 3) until the plugin confirms them.
	ResumeBuffer int
	// MaxGrace caps the plugin's grace_seconds: the longest the device
	// keeps commands running after the exec leg drops.
	MaxGrace time.Duration
	// MaxVersion is the newest protocol version to offer. Defaults to
	// protocol.Version. Tests use it to act as an older client.
	MaxVersion int
	// DiskStat, for tests, replaces the measuring of a path's file system
	// for the disk report (docs/protocol.md section 4.15).
	DiskStat func(path string) (DiskStat, error)
	// OnWelcome, when set, is called with each accepted welcome, before
	// the leg serves requests. It must not block.
	OnWelcome func(protocol.Welcome)
}

// Client is the device side of the exec leg. Commands belong to the
// client, not to one connection, so that a version 3 leg can resume them
// after a reconnect (docs/protocol.md section 4.7).
type Client struct {
	opts Options

	// late is the leg that takes late traces, nil without one.
	late       atomic.Pointer[session]
	traceSpool *lateTraceSpool

	// startMu guards lastStart, the time of the last Firefox start.
	startMu   sync.Mutex
	lastStart time.Time

	// seq numbers every command message written, across connections.
	// acked is the highest seq the plugin confirmed by answering a ping
	// written after it.
	seq   atomic.Uint64
	acked atomic.Uint64
	sweep chan struct{}
	wg    sync.WaitGroup
	// stopping is closed when Run returns: a late trace still waiting for
	// its command's background job is then dropped, so that the stop does
	// not wait for the job (it may run for a day).
	stopping chan struct{}

	mu        sync.Mutex
	cmds      map[string]*command
	parkGen   uint64
	parkTimer *time.Timer

	// calls counts browser operations and MCP calls in flight. draining
	// refuses new work once Drain found the device idle.
	calls    atomic.Int64
	draining atomic.Bool
}

// drainingMessage ends the refusal of work that arrives after Drain.
const drainingMessage = "is restarting for an update; try again in a few seconds"

// Busy reports whether the device holds a command that would not survive
// a restart of the daemon (running, or with output or an exit the plugin
// has not confirmed), or runs a browser operation or an MCP call. A
// command in the spool survives a restart: the next daemon adopts it.
func (c *Client) Busy() bool {
	c.mu.Lock()
	n := 0
	for _, cmd := range c.cmds {
		if !cmd.durable() {
			n++
		}
	}
	c.mu.Unlock()
	return n > 0 || c.calls.Load() > 0
}

// Drain reports whether the device is idle and, when it is, refuses all
// new commands, browser operations and MCP calls from then on, so that the
// daemon can stop without cutting off work. When it returns false nothing
// changes.
func (c *Client) Drain() bool {
	if c.Busy() {
		return false
	}
	c.draining.Store(true)
	if c.Busy() {
		c.draining.Store(false)
		return false
	}
	return true
}

// beginCall counts a browser operation or MCP call in flight. It returns
// false, counting nothing, once the device drains.
func (c *Client) beginCall() bool {
	c.calls.Add(1)
	if c.draining.Load() {
		c.calls.Add(-1)
		return false
	}
	return true
}

func (c *Client) endCall() { c.calls.Add(-1) }

// New returns a client. It refuses to run on Windows.
func New(opts Options) (*Client, error) {
	if runtime.GOOS == "windows" && opts.WinShell == nil {
		return nil, ErrWindows
	}
	if opts.Hub == nil || opts.Allow == nil {
		return nil, errors.New("device: Hub and Allow are required")
	}
	if opts.Shell == "" {
		opts.Shell = "bash"
	}
	if opts.TempDir == "" {
		opts.TempDir = os.TempDir()
	}
	if opts.Home == "" {
		opts.Home = os.Getenv("HOME")
		if runtime.GOOS == "windows" {
			opts.Home, _ = os.UserHomeDir()
		}
	}
	if opts.Hostname == "" {
		opts.Hostname, _ = os.Hostname()
	}
	if opts.Env == nil {
		opts.Env = os.Environ()
	}
	setDefault(&opts.MinBackoff, time.Second)
	setDefault(&opts.MaxBackoff, 30*time.Second)
	setDefault(&opts.FastRetry, DefaultFastRetry)
	setDefault(&opts.PingInterval, protocol.PingInterval)
	setDefault(&opts.PingTimeout, protocol.PingTimeout)
	setDefault(&opts.HelloTimeout, protocol.HelloTimeout)
	setDefault(&opts.SilenceTimeout, SilenceTimeout)
	setDefault(&opts.StableAfter, StableAfter)
	if opts.Now == nil {
		opts.Now = time.Now
	}
	setDefault(&opts.MaxGrace, DefaultMaxGrace)
	if opts.ResumeBuffer <= 0 {
		opts.ResumeBuffer = DefaultResumeBuffer
	}
	if opts.MaxVersion < protocol.MinVersion || opts.MaxVersion > protocol.Version {
		opts.MaxVersion = protocol.Version
	}
	opts.MaxBackoff = max(opts.MaxBackoff, opts.MinBackoff)
	c := &Client{opts: opts, cmds: map[string]*command{}, sweep: make(chan struct{}, 1), stopping: make(chan struct{})}
	if opts.Spool != nil {
		q, err := openLateTraceSpool(opts.Spool.Dir)
		if err != nil {
			slog.Warn("Could not open the late file tracking spool", "error", err)
		} else {
			c.traceSpool = q
		}
	}
	return c, nil
}

func setDefault(d *time.Duration, v time.Duration) {
	if *d <= 0 {
		*d = v
	}
}

// Hello returns the hello message the client sends.
func (c *Client) Hello() protocol.Hello {
	h := protocol.Hello{
		Type: protocol.TypeHello, Version: protocol.MinVersion, MaxVersion: c.opts.MaxVersion, Roots: c.opts.Allow.Roots(),
		TempDir: c.opts.TempDir, Home: c.opts.Home, Hostname: c.opts.Hostname, OS: runtime.GOOS, Arch: runtime.GOARCH,
		Shell: c.opts.Shell, ClientVersion: c.opts.ClientVersion,
		Capabilities: []string{protocol.CapabilityDetach},
	}
	if !c.opts.NoFileRead {
		h.Capabilities = append(h.Capabilities, protocol.CapabilityFileRead)
	}
	h.Capabilities = append(h.Capabilities, protocol.CapabilityFileRemove)
	if c.opts.Spool != nil {
		h.Capabilities = append(h.Capabilities, protocol.CapabilityProcOwner)
	}
	if c.opts.Spool != nil && (c.opts.Spool.Tracer != nil || c.traceSpool != nil && c.traceSpool.hasReports()) {
		h.Capabilities = append(h.Capabilities, protocol.CapabilityLateTrace)
		if c.traceSpool != nil {
			h.Capabilities = append(h.Capabilities, protocol.CapabilityLateTraceAck)
		}
	}
	if ws := c.opts.WinShell; ws != nil {
		h.Shell, h.TempDir, h.Home = ws.Kind, ws.ToWire(h.TempDir), ws.ToWire(h.Home)
		h.Roots = make([]string, 0, len(c.opts.Allow.Roots()))
		for _, r := range c.opts.Allow.Roots() {
			h.Roots = append(h.Roots, ws.ToWire(r))
		}
	}
	if c.opts.Browser != nil {
		h.Capabilities = append(h.Capabilities, protocol.CapabilityBrowser)
	}
	if c.opts.MCP != nil && len(c.opts.MCP.Names()) > 0 {
		h.Capabilities = append(h.Capabilities, protocol.CapabilityMCP)
		h.MCPServers = c.opts.MCP.Names()
	}
	if h.MaxVersion >= protocol.ResumeVersion {
		h.Capabilities = append(h.Capabilities, protocol.CapabilityExecHandoff, protocol.CapabilityKernelInput)
	}
	return h
}

// Run connects and serves until ctx ends or the hub or plugin tells the
// device to stop: hubapi.ErrUnauthorized, ErrReplaced or
// ErrUnsupportedVersion. Every other drop is retried with backoff. With a
// spool, Run first adopts the commands an earlier daemon left there, and
// when ctx ends it leaves the commands in the spool running for the next
// daemon. It kills every other command it still holds before it returns.
func (c *Client) Run(ctx context.Context) error {
	sctx, stopSweep := context.WithCancel(ctx)
	c.wg.Go(func() { c.sweeper(sctx) })
	if c.traceSpool != nil {
		c.wg.Go(func() { c.collectLateTraces(sctx) })
	}
	c.adopt(ctx)
	stopped := false
	defer func() {
		stopSweep()
		if stopped {
			c.leave()
		} else {
			c.killAll("the exec leg stopped for good")
		}
		close(c.stopping)
		c.wg.Wait()
	}()
	backoff := c.opts.MinBackoff
	var fastUntil time.Time
	for {
		up, err := c.serveOnce(ctx)
		if ctx.Err() != nil {
			stopped = true
			return nil //nolint:nilerr // shutdown is not an error
		}
		if isFatal(err) {
			return err
		}
		if up >= c.opts.StableAfter {
			backoff = c.opts.MinBackoff
			fastUntil = time.Now().Add(c.opts.FastRetry)
		}
		wait := backoff
		if time.Now().Before(fastUntil) {
			wait = c.opts.MinBackoff
		} else {
			backoff = min(backoff*2, c.opts.MaxBackoff)
		}
		slog.Warn("Exec leg lost; reconnecting", "error", err, "in", wait)
		if !sleep(ctx, wait) {
			stopped = true
			return nil
		}
	}
}

func isFatal(err error) bool {
	return errors.Is(err, hubapi.ErrUnauthorized) || errors.Is(err, ErrReplaced) || errors.Is(err, ErrUnsupportedVersion) ||
		errors.Is(err, ErrUnsupportedOS)
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// stopError maps a close code from the hub or plugin that means "stop"
// (docs/protocol.md section 2.3) to its error, with the peer's reason, and
// returns nil for every other close.
func stopError(err error) error {
	var base error
	switch int(websocket.CloseStatus(err)) {
	case protocol.CloseUnauthorized:
		base = hubapi.ErrUnauthorized
	case protocol.CloseReplaced:
		base = ErrReplaced
	case protocol.CloseUnsupportedVersion:
		base = ErrUnsupportedVersion
	case protocol.CloseUnsupportedPlatform:
		base = ErrUnsupportedOS
	default:
		return nil
	}
	var ce websocket.CloseError
	if errors.As(err, &ce) && ce.Reason != "" {
		return fmt.Errorf("%w: %s", base, ce.Reason)
	}
	return base
}

// resumable reports whether the commands of a version 3 leg that ended
// with err may wait for a resume. A gateway that stops (close 1012) loses
// its pending commands, so nothing would resume them.
func resumable(err error) bool {
	return int(websocket.CloseStatus(err)) != protocol.CloseServiceRestart && stopError(err) == nil
}

type session struct {
	c         *Client
	conn      *websocket.Conn
	ctx       context.Context //nolint:containedctx // the connection's lifetime, for writes from command goroutines
	cancel    context.CancelFunc
	name      string
	version   int
	lastSeen  atomic.Int64
	pingSeq   atomic.Int64
	wmu       sync.Mutex
	retired   bool
	handoffID string
	pmu       sync.Mutex
	pings     map[int64]uint64
	wg        sync.WaitGroup
	// browser is true when the leg negotiated protocol.CapabilityBrowser.
	// calls holds the cancel function of each browser request in flight.
	browser bool
	bmu     sync.Mutex
	calls   map[string]context.CancelFunc
	// starts holds the cancel function of each browser_start in flight.
	starts map[string]context.CancelFunc
	// mcp is true when the leg negotiated protocol.CapabilityMCP.
	// mcpCalls holds the cancel function of each MCP request in flight.
	mcp      bool
	mcpCalls map[string]context.CancelFunc
	// fileRead is true when the leg negotiated protocol.CapabilityFileRead.
	// fileCalls holds the cancel function of each file request in flight.
	fileRead  bool
	fileCalls map[string]context.CancelFunc
	// lateTrace is true when the leg negotiated protocol.CapabilityLateTrace.
	lateTrace    bool
	lateTraceAck bool
	deviceID     string
	// fileRemove is true when the leg negotiated protocol.CapabilityFileRemove.
	fileRemove bool
	// procOwner is true when the leg negotiated protocol.CapabilityProcOwner.
	procOwner   bool
	kernelInput bool
}

func (s *session) write(ctx context.Context, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.writeFrame(ctx, websocket.MessageText, data)
}

func (s *session) writeFrame(ctx context.Context, typ websocket.MessageType, data []byte) error {
	if s.retired {
		return context.Canceled
	}
	wctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return s.conn.Write(wctx, typ, data)
}

func (s *session) sendRaw(ctx context.Context, data []byte) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.writeFrame(ctx, websocket.MessageText, data)
}

func (s *session) send(ctx context.Context, v any) error {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	return s.write(ctx, v)
}

// sendCmd writes an output or exit message and returns its seq, which is
// 0 when the write failed.
func (s *session) sendCmd(ctx context.Context, v any) uint64 {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	seq := s.c.seq.Add(1)
	if s.write(ctx, v) != nil {
		return 0
	}
	return seq
}

// ping writes an application ping and remembers which command messages
// were written before it: the plugin's pong confirms them, because the hub
// relays in order and the plugin handles messages in order. The mark is
// stored before the write, because the pong can arrive before the write
// returns.
func (s *session) ping(ctx context.Context) {
	s.wmu.Lock()
	defer s.wmu.Unlock()
	n := s.pingSeq.Add(1)
	s.pmu.Lock()
	s.pings[n] = s.c.seq.Load()
	s.pmu.Unlock()
	if s.write(ctx, protocol.Ping{Type: protocol.TypePing, Seq: n}) != nil {
		s.pmu.Lock()
		delete(s.pings, n)
		s.pmu.Unlock()
	}
}

func (s *session) pong(n int64) {
	s.pmu.Lock()
	mark, ok := s.pings[n]
	for k := range s.pings {
		if k <= n {
			delete(s.pings, k)
		}
	}
	s.pmu.Unlock()
	if !ok {
		return
	}
	for {
		old := s.c.acked.Load()
		if mark <= old || s.c.acked.CompareAndSwap(old, mark) {
			break
		}
	}
	select {
	case s.c.sweep <- struct{}{}:
	default:
	}
}

func (s *session) touch() { s.lastSeen.Store(s.c.opts.Now().UnixNano()) }

// serveOnce runs one connection. It returns how long the connection was
// up after the welcome, and why it ended.
func (c *Client) serveOnce(ctx context.Context) (time.Duration, error) {
	dctx, dcancel := context.WithTimeout(ctx, dialTimeout)
	conn, err := c.opts.Hub.DialLeg(dctx, hubapi.PathExecLeg)
	dcancel()
	if err != nil {
		return 0, err
	}
	defer func() { _ = conn.CloseNow() }()

	var total time.Duration
	var handoffID string
	for {
		s := &session{c: c, conn: conn, pings: map[int64]uint64{},
			calls: map[string]context.CancelFunc{}, mcpCalls: map[string]context.CancelFunc{},
			fileCalls: map[string]context.CancelFunc{}}
		up, err := s.serve(ctx, handoffID)
		total += up
		if s.handoffID == "" || ctx.Err() != nil {
			return total, err
		}
		handoffID = s.handoffID
	}
}

func (s *session) serve(ctx context.Context, handoffID string) (time.Duration, error) {
	c, conn := s.c, s.conn
	connCtx, cancel := context.WithCancel(ctx)
	s.ctx, s.cancel = connCtx, cancel
	defer func() {
		cancel()
		s.wg.Wait()
	}()

	hello := c.Hello()
	hello.HandoffID = handoffID
	if err := s.send(connCtx, hello); err != nil {
		return 0, fmt.Errorf("hello: %w", err)
	}
	welcome, err := s.readWelcome(connCtx)
	if err != nil {
		if !resumable(err) {
			c.killAll("the exec leg closed for good")
		}
		return 0, err
	}
	if welcome.Version < protocol.MinVersion || welcome.Version > c.opts.MaxVersion {
		reason := fmt.Sprintf("talaria %s speaks protocol %d to %d; plugin %s chose %d",
			c.opts.ClientVersion, protocol.MinVersion, c.opts.MaxVersion, cut(welcome.PluginVersion, 16), welcome.Version)
		_ = conn.Close(protocol.CloseUnsupportedVersion, reason)
		return 0, fmt.Errorf("%w: %s", ErrUnsupportedVersion, reason)
	}
	if c.opts.OnWelcome != nil {
		c.opts.OnWelcome(*welcome)
	}
	s.version = welcome.Version
	s.name = welcome.Name
	if s.name == "" {
		s.name = c.opts.Hostname
	}
	grace := min(time.Duration(welcome.GraceSeconds*float64(time.Second)), c.opts.MaxGrace)
	s.touch()
	if s.version >= protocol.ResumeVersion {
		s.kernelInput = slices.Contains(welcome.Capabilities, protocol.CapabilityKernelInput)
		r, err := s.readResume(connCtx)
		if err != nil {
			if !resumable(err) {
				c.killAll("the exec leg closed for good")
			}
			return 0, err
		}
		c.resume(connCtx, s, r)
	} else {
		c.killAll("the plugin speaks protocol 2, which cannot resume commands")
	}
	s.browser = c.opts.Browser != nil && slices.Contains(welcome.Capabilities, protocol.CapabilityBrowser)
	if d, ok := c.opts.Browser.(interface{ SetDeviceID(id string) }); ok && welcome.DeviceID != "" {
		d.SetDeviceID(welcome.DeviceID)
	}
	if d, ok := c.opts.Browser.(interface{ SetPluginVersion(v string) }); ok && welcome.PluginVersion != "" {
		d.SetPluginVersion(welcome.PluginVersion)
	}
	s.mcp = c.opts.MCP != nil && slices.Contains(c.Hello().Capabilities, protocol.CapabilityMCP) &&
		slices.Contains(welcome.Capabilities, protocol.CapabilityMCP)
	s.fileRead = !c.opts.NoFileRead && slices.Contains(welcome.Capabilities, protocol.CapabilityFileRead)
	s.deviceID = welcome.DeviceID
	s.lateTrace = slices.Contains(welcome.Capabilities, protocol.CapabilityLateTrace)
	s.lateTraceAck = s.lateTrace && s.deviceID != "" && slices.Contains(welcome.Capabilities, protocol.CapabilityLateTraceAck) &&
		slices.Contains(c.Hello().Capabilities, protocol.CapabilityLateTraceAck)
	if s.lateTraceAck {
		s.wg.Go(func() { s.deliverLateTraces(connCtx) })
	}
	s.procOwner = slices.Contains(welcome.Capabilities, protocol.CapabilityProcOwner)
	s.fileRemove = slices.Contains(welcome.Capabilities, protocol.CapabilityFileRemove)
	if s.lateTrace {
		c.late.Store(s)
		defer c.late.CompareAndSwap(s, nil)
	}
	connected := time.Now()
	slog.Info("Exec leg connected", "device_id", welcome.DeviceID, "name", welcome.Name, "protocol", s.version,
		"plugin_version", welcome.PluginVersion, "hermes_version", welcome.HermesVersion, "hermes_image", welcome.HermesImage,
		"roots", c.opts.Allow.Roots(),
		"browser", s.browser, "mcp", s.mcp, "file_read", s.fileRead)

	if s.browser {
		s.wg.Go(func() { s.browserStatus(connCtx) })
	}
	s.wg.Go(func() { s.diskReports(connCtx) })
	s.wg.Go(func() { s.controlPings(connCtx) })
	s.wg.Go(func() { s.appPings(connCtx) })
	err = s.readLoop(connCtx)
	up := time.Since(connected)
	if s.handoffID == "" {
		_ = conn.CloseNow()
	} else {
		s.wmu.Lock()
		s.retired = true
		s.wmu.Unlock()
	}
	cancel()
	s.wg.Wait()
	switch {
	case ctx.Err() != nil:
	case s.version >= protocol.ResumeVersion && grace > 0 && resumable(err):
		c.park(s, grace)
	default:
		c.killAll("the exec leg closed and the plugin will not resume its commands")
	}
	return up, err
}

func (s *session) readWelcome(ctx context.Context) (*protocol.Welcome, error) {
	hctx, cancel := context.WithTimeout(ctx, s.c.opts.HelloTimeout)
	defer cancel()
	for {
		_, data, err := s.conn.Read(hctx)
		if err != nil {
			if se := stopError(err); se != nil {
				return nil, se
			}
			if hctx.Err() != nil && ctx.Err() == nil {
				return nil, ErrNoWelcome
			}
			return nil, fmt.Errorf("welcome: %w", err)
		}
		var env protocol.Envelope
		if json.Unmarshal(data, &env) != nil || env.Type != protocol.TypeWelcome {
			slog.Debug("Ignoring message before welcome", "type", env.Type)
			continue
		}
		var w protocol.Welcome
		if err := json.Unmarshal(data, &w); err != nil {
			return nil, fmt.Errorf("welcome: %w", err)
		}
		return &w, nil
	}
}

// readResume reads the resume that a version 3 plugin sends right after
// its welcome. Pings before it are answered.
func (s *session) readResume(ctx context.Context) (*protocol.Resume, error) {
	hctx, cancel := context.WithTimeout(ctx, s.c.opts.HelloTimeout)
	defer cancel()
	for {
		_, data, err := s.conn.Read(hctx)
		if err != nil {
			if se := stopError(err); se != nil {
				return nil, se
			}
			if hctx.Err() != nil && ctx.Err() == nil {
				_ = s.conn.Close(websocket.StatusProtocolError, "expected resume")
				return nil, ErrNoResume
			}
			return nil, fmt.Errorf("resume: %w", err)
		}
		var env protocol.Envelope
		_ = json.Unmarshal(data, &env)
		switch env.Type {
		case protocol.TypeResume:
			var r protocol.Resume
			if err := json.Unmarshal(data, &r); err != nil {
				_ = s.conn.Close(websocket.StatusProtocolError, "malformed resume")
				return nil, fmt.Errorf("resume: %w", err)
			}
			return &r, nil
		case protocol.TypePing:
			var p protocol.Ping
			if json.Unmarshal(data, &p) == nil {
				_ = s.send(ctx, protocol.Ping{Type: protocol.TypePong, Seq: p.Seq})
			}
		default:
			_ = s.conn.Close(websocket.StatusProtocolError, "expected resume")
			return nil, fmt.Errorf("%w: got %q", ErrNoResume, env.Type)
		}
	}
}

func (s *session) beginHandoff(data []byte) bool {
	var boundary protocol.ExecHandoff
	if s.version < protocol.ResumeVersion || json.Unmarshal(data, &boundary) != nil || boundary.ID == "" {
		return false
	}
	s.handoffID = boundary.ID
	return true
}

func (s *session) readLoop(ctx context.Context) error {
	for {
		typ, data, err := s.conn.Read(ctx)
		if err != nil {
			if se := stopError(err); se != nil {
				return se
			}
			return fmt.Errorf("read: %w", err)
		}
		s.touch()
		var env protocol.Envelope
		if err := json.Unmarshal(data, &env); err != nil {
			slog.Warn("Ignoring malformed message", "error", err)
			continue
		}
		switch env.Type {
		case protocol.TypeExecHandoff:
			if s.beginHandoff(data) {
				return nil
			}
		case protocol.TypeTraceAck:
			var ack protocol.TraceAck
			if s.lateTraceAck && json.Unmarshal(data, &ack) == nil {
				if err := s.c.traceSpool.ack(lateTraceKey{Device: s.deviceID, ID: ack.ID}); err != nil {
					slog.Warn("Could not acknowledge a late file tracking report", "id", ack.ID, "error", err)
				}
			}
		case protocol.TypeExec, protocol.TypeKernelInput, protocol.TypeKill, protocol.TypeDetach:
			s.commandRequest(ctx, env.Type, typ, data)
		case protocol.TypeBrowser:
			if !s.browser {
				slog.Debug("Ignoring browser request on a leg without the browser capability")
				continue
			}
			var req protocol.Browser
			if err := json.Unmarshal(data, &req); err != nil {
				slog.Warn("Ignoring malformed browser request", "error", err)
				continue
			}
			s.browserCall(ctx, req)
		case protocol.TypeMCP:
			s.mcpRequest(ctx, data)
		case protocol.TypeFileStat, protocol.TypeFileRead, protocol.TypeFileRemove:
			s.fileRequest(ctx, env.Type, data)
		case protocol.TypeProcOwner:
			s.procOwnerRequest(ctx, data)
		case protocol.TypeBrowserStart:
			if !s.browser {
				continue
			}
			var req protocol.BrowserStart
			if err := json.Unmarshal(data, &req); err != nil {
				slog.Warn("Ignoring malformed browser_start", "error", err)
				continue
			}
			s.browserStart(ctx, req)
		case protocol.TypePing:
			var p protocol.Ping
			if err := json.Unmarshal(data, &p); err == nil {
				_ = s.send(ctx, protocol.Ping{Type: protocol.TypePong, Seq: p.Seq})
			}
		case protocol.TypePong:
			var p protocol.Ping
			if err := json.Unmarshal(data, &p); err == nil {
				s.pong(p.Seq)
			}
		default:
			slog.Debug("Ignoring message", "type", env.Type)
		}
	}
}

func (s *session) commandRequest(ctx context.Context, kind string, typ websocket.MessageType, data []byte) {
	switch kind {
	case protocol.TypeExec:
		var req protocol.Exec
		if err := json.Unmarshal(data, &req); err != nil {
			slog.Warn("Ignoring malformed exec", "error", err)
			return
		}
		s.c.exec(ctx, s, req)
	case protocol.TypeKernelInput:
		if typ == websocket.MessageText {
			s.receiveKernelInput(data)
		}
	case protocol.TypeKill:
		var req protocol.Kill
		if err := json.Unmarshal(data, &req); err == nil {
			s.c.kill(req.ID)
			s.cancelBrowser(req.ID)
			s.cancelMCP(req.ID)
			s.cancelFile(req.ID)
		}
	case protocol.TypeDetach:
		var req protocol.Detach
		if err := json.Unmarshal(data, &req); err == nil {
			s.c.detach(req.ID)
		}
	}
}

// controlPings sends WebSocket ping frames and drops the hop when a pong
// does not come back within PingTimeout.
func (s *session) controlPings(ctx context.Context) {
	t := time.NewTicker(s.c.opts.PingInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, s.c.opts.PingTimeout)
			err := s.conn.Ping(pctx)
			cancel()
			if err != nil && ctx.Err() == nil {
				slog.Warn("WebSocket ping failed; dropping the exec leg", "error", err)
				s.drop("ping timeout")
				return
			}
		}
	}
}

// appPings sends application pings through the hub to the plugin and
// drops the connection after SilenceTimeout without any message.
func (s *session) appPings(ctx context.Context) {
	pingT := time.NewTicker(s.c.opts.PingInterval)
	defer pingT.Stop()
	checkT := time.NewTicker(max(s.c.opts.SilenceTimeout/8, time.Millisecond))
	defer checkT.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-pingT.C:
			s.ping(ctx)
		case <-checkT.C:
			if silent := s.c.opts.Now().Sub(time.Unix(0, s.lastSeen.Load())); silent >= s.c.opts.SilenceTimeout {
				slog.Warn("No message from the device plugin; dropping the exec leg", "silent", silent.Round(time.Millisecond))
				s.drop("no message")
				return
			}
		}
	}
}

// drop sends a ClosePingTimeout close frame and tears the connection down
// within a second, whether or not the peer answers.
func (s *session) drop(reason string) {
	done := make(chan struct{})
	s.wg.Go(func() {
		_ = s.conn.Close(protocol.ClosePingTimeout, reason)
		close(done)
	})
	select {
	case <-done:
	case <-time.After(time.Second):
	}
	s.cancel()
}

// command is one command the plugin started, running or finished. A
// finished command stays until the plugin confirms its exit, so that a
// resume can send the exit again.
type command struct {
	id  string
	max int
	// cwd is the command's folder, "" for an adopted command.
	cwd    string
	kernel *kernelInput

	mu      sync.Mutex
	proc    *executor.Process
	link    *session
	partial []byte
	next    int64
	// fpos counts the output bytes read from the command: for a command
	// in the spool, the offset in its output file.
	fpos    int64
	chunks  []chunk
	size    int
	exit    *protocol.Exit
	exitSeq uint64
}

// chunk is one output message. seq is 0 until it was written. fend is
// the command's fpos at the chunk's end.
type chunk struct {
	off  int64
	data string
	seq  uint64
	fend int64
}

// durable reports whether the command survives a restart of the daemon.
func (cmd *command) durable() bool {
	cmd.mu.Lock()
	defer cmd.mu.Unlock()
	return cmd.proc != nil && cmd.proc.Durable()
}

// forget drops the command's spool entry once it has ended.
func (cmd *command) forget() {
	cmd.mu.Lock()
	p := cmd.proc
	cmd.mu.Unlock()
	if p != nil {
		p.Forget()
	}
}

func (cmd *command) running() bool {
	cmd.mu.Lock()
	defer cmd.mu.Unlock()
	return cmd.exit == nil && cmd.proc != nil
}

func (cmd *command) canResume(s *session) bool { return cmd.kernel == nil || s.kernelInput }

func (cmd *command) onOutput(b []byte) {
	cmd.mu.Lock()
	defer cmd.mu.Unlock()
	cmd.fpos += int64(len(b))
	cmd.partial = append(cmd.partial, b...)
	cut := completeUTF8(cmd.partial)
	if cut == 0 {
		return
	}
	cmd.emit(cmd.partial[:cut], cmd.fpos-int64(len(cmd.partial)-cut))
	cmd.partial = append(cmd.partial[:0], cmd.partial[cut:]...)
}

// emit buffers and sends one chunk, which ends at fpos fend. Call with mu
// held.
func (cmd *command) emit(b []byte, fend int64) {
	ch := chunk{off: cmd.next, data: validUTF8(b), fend: fend}
	cmd.next += int64(len(ch.data))
	cmd.chunks = append(cmd.chunks, ch)
	cmd.size += len(ch.data)
	for cmd.size > cmd.max && len(cmd.chunks) > 1 {
		cmd.size -= len(cmd.chunks[0].data)
		cmd.chunks = cmd.chunks[1:]
	}
	if cmd.size > cmd.max {
		cmd.keepTail()
	}
	if cmd.link != nil {
		cmd.chunks[len(cmd.chunks)-1].seq = cmd.link.sendCmd(cmd.link.ctx, protocol.Output{
			Type: protocol.TypeOutput, ID: cmd.id, Data: ch.data, Offset: ch.off,
		})
	}
}

// keepTail cuts the only buffered chunk to its last max bytes, on a rune
// boundary, so one large write cannot exceed the resume buffer. Call with mu held.
func (cmd *command) keepTail() {
	ch := &cmd.chunks[0]
	cut := len(ch.data) - cmd.max
	for cut < len(ch.data) && !utf8.RuneStart(ch.data[cut]) {
		cut++
	}
	ch.off += int64(cut)
	ch.data = ch.data[cut:]
	cmd.size = len(ch.data)
}

// finish records the exit and sends it. It reports whether the command
// was linked to a version 2 leg, which never resumes it.
func (cmd *command) finish(exit protocol.Exit) bool {
	cmd.mu.Lock()
	defer cmd.mu.Unlock()
	if len(cmd.partial) > 0 {
		cmd.emit(cmd.partial, cmd.fpos)
		cmd.partial = nil
	}
	cmd.exit = &exit
	if cmd.link != nil {
		cmd.exitSeq = cmd.link.sendCmd(cmd.link.ctx, exit)
		return cmd.link.version < protocol.ResumeVersion
	}
	return false
}

// trim drops chunks the plugin confirmed and reports whether the plugin
// also confirmed the exit.
func (cmd *command) trim(acked uint64) bool {
	cmd.mu.Lock()
	i := 0
	for i < len(cmd.chunks) && cmd.chunks[i].seq != 0 && cmd.chunks[i].seq <= acked {
		cmd.size -= len(cmd.chunks[i].data)
		i++
	}
	confirm := cmd.dropLocked(i)
	done := cmd.exit != nil && cmd.exitSeq != 0 && cmd.exitSeq <= acked
	cmd.mu.Unlock()
	confirm()
	return done
}

// dropLocked drops the first n chunks, which the plugin has, and returns
// the function that records this in the spool. Call with mu held, and the
// result without.
func (cmd *command) dropLocked(n int) func() {
	if n == 0 {
		return func() {}
	}
	last := cmd.chunks[n-1]
	cmd.chunks = cmd.chunks[n:]
	p := cmd.proc
	if p == nil {
		return func() {}
	}
	return func() { p.Confirm(last.fend, last.off+int64(len(last.data))) }
}

// attach links the command to s and sends the output from offset on, and
// the exit when the command has ended.
func (cmd *command) attach(s *session, offset int64) {
	cmd.mu.Lock()
	cmd.link = s
	if cmd.kernel != nil {
		cmd.kernel.setLeg(s)
	}
	i := 0
	for i < len(cmd.chunks) && cmd.chunks[i].off+int64(len(cmd.chunks[i].data)) <= offset {
		cmd.size -= len(cmd.chunks[i].data)
		i++
	}
	confirm := cmd.dropLocked(i)
	defer func() {
		cmd.mu.Unlock()
		confirm()
	}()
	for i := range cmd.chunks {
		ch := &cmd.chunks[i]
		ch.seq = s.sendCmd(s.ctx, protocol.Output{Type: protocol.TypeOutput, ID: cmd.id, Data: ch.data, Offset: ch.off})
	}
	if cmd.exit != nil {
		cmd.exitSeq = s.sendCmd(s.ctx, *cmd.exit)
	}
}

func (cmd *command) unlink(s *session) {
	cmd.mu.Lock()
	defer cmd.mu.Unlock()
	if cmd.link == s {
		cmd.link = nil
		if cmd.kernel != nil {
			cmd.kernel.setLeg(nil)
		}
	}
}

func (cmd *command) kill() {
	if cmd.kernel != nil {
		if p := cmd.kernel.stop(); p != nil {
			p.Kill()
		}
		return
	}
	cmd.mu.Lock()
	p, done := cmd.proc, cmd.exit != nil
	cmd.mu.Unlock()
	if p != nil && !done {
		slog.Info("Killing command", "id", cmd.id, "pid", p.Pid())
		p.Kill()
	}
}

// cut shortens s to at most n bytes, on a character boundary, so close
// reasons stay under the hub's 120-byte cut.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// validUTF8 replaces each invalid byte with U+FFFD, as encoding/json would,
// so that offsets count the bytes the plugin receives.
func validUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		if r == utf8.RuneError && n == 1 {
			sb.WriteRune(utf8.RuneError)
		} else {
			sb.Write(b[:n])
		}
		b = b[n:]
	}
	return sb.String()
}

func (c *Client) remove(cmd *command) {
	c.mu.Lock()
	if c.cmds[cmd.id] == cmd {
		delete(c.cmds, cmd.id)
	}
	c.mu.Unlock()
	cmd.forget()
}

func (c *Client) snapshot() []*command {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*command, 0, len(c.cmds))
	for _, cmd := range c.cmds {
		out = append(out, cmd)
	}
	return out
}

// sweeper drops what the plugin confirmed, after each pong.
func (c *Client) sweeper(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.sweep:
		}
		acked := c.acked.Load()
		for _, cmd := range c.snapshot() {
			if cmd.trim(acked) {
				c.remove(cmd)
			}
		}
	}
}

// takeAll forgets every command and stops the grace timer.
func (c *Client) takeAll() map[string]*command {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.takeAllLocked()
}

func (c *Client) takeAllLocked() map[string]*command {
	cmds := c.cmds
	c.cmds = map[string]*command{}
	c.parkGen++
	if c.parkTimer != nil {
		c.parkTimer.Stop()
		c.parkTimer = nil
	}
	return cmds
}

func killEach(cmds map[string]*command, why string) {
	n := 0
	for _, cmd := range cmds {
		if cmd.running() {
			n++
		}
		cmd.kill()
		cmd.forget()
	}
	if n > 0 {
		slog.Warn("Killing commands", "count", n, "why", why)
	}
}

// killAll kills every running command and forgets every command.
func (c *Client) killAll(why string) { killEach(c.takeAll(), why) }

// leave is what a daemon that stops does with its commands: it releases
// each one in the spool to the next daemon, running or not, and kills the
// rest.
func (c *Client) leave() {
	kill := map[string]*command{}
	n := 0
	for id, cmd := range c.takeAll() {
		if !cmd.durable() {
			kill[id] = cmd
			continue
		}
		cmd.mu.Lock()
		p := cmd.proc
		cmd.mu.Unlock()
		p.Release()
		n++
	}
	if n > 0 {
		slog.Info("Leaving commands running for the next daemon", "count", n)
	}
	killEach(kill, "the daemon stopped")
}

// adopt takes over the commands an earlier daemon left in the spool and
// keeps them for a resume, as after a drop, for MaxGrace.
func (c *Client) adopt(ctx context.Context) {
	sp := c.opts.Spool
	if sp == nil {
		return
	}
	var dups []*executor.Process
	n := 0
	for _, a := range sp.Adoptable() {
		cmd := &command{id: a.ID, max: c.opts.ResumeBuffer, next: a.Wire, fpos: a.File}
		p := sp.Adopt(a, cmd.onOutput) //nolint:contextcheck // a command outlives the daemon's context; its scope check has its own timeout
		cmd.mu.Lock()
		cmd.proc = p
		cmd.mu.Unlock()
		c.mu.Lock()
		_, dup := c.cmds[a.ID]
		if !dup {
			c.cmds[a.ID] = cmd
		}
		c.mu.Unlock()
		if dup {
			dups = append(dups, p)
			continue
		}
		n++
		c.wait(ctx, cmd, p)
	}
	for _, p := range dups {
		p.Kill()
		p.Forget()
	}
	if n > 0 {
		slog.Info("Adopted commands from the previous daemon", "count", n, "spool", sp.Dir)
		c.park(nil, c.opts.MaxGrace)
	}
}

// wait reports the end of the command's process p to the plugin, unless
// the daemon releases it first.
func (c *Client) wait(ctx context.Context, cmd *command, p *executor.Process) {
	c.wg.Go(func() {
		res, err := p.Wait(context.WithoutCancel(ctx))
		if err != nil {
			return
		}
		exit := exitMessage(cmd.id, res)
		if cmd.kernel != nil {
			if failure := cmd.kernel.finish(); failure != "" {
				exit.Error = failure
			}
		}
		if res.Trace != nil {
			exit.Trace = traceMessage(res.Trace, c.traceContext(cmd.cwd))
		}
		if res.LateWatch != nil {
			c.queueLateWatch(cmd, p, res.LateWatch)
		}
		c.finished(cmd, exit)
		if res.Late != nil {
			c.wg.Go(func() { c.sendLate(cmd, res.Late) })
		}
		if res.OOM {
			slog.Warn("Command killed: out of memory", "id", cmd.id, "memory_max", res.MemoryMax)
		}
		slog.Debug("Command ended", "id", cmd.id, "code", res.Code, "killed", res.Killed, "signal", res.Signal)
	})
}

// sendLate sends the report of a command that outlived its exit, on the
// current leg, when the leg takes it. A report with no leg to take it is
// dropped: the plugin then falls back to the command's own words.
func (c *Client) sendLate(cmd *command, late <-chan *fstrack.Report) {
	var rep *fstrack.Report
	select {
	case rep = <-late:
	case <-c.stopping:
		slog.Debug("Daemon stops; dropping a late trace that waits for a background job", "id", cmd.id)
		return
	}
	if rep == nil {
		return
	}
	s := c.late.Load()
	if s == nil {
		slog.Debug("No leg for a late trace", "id", cmd.id)
		return
	}
	msg := protocol.LateTrace{Type: protocol.TypeTrace, ID: cmd.id, Trace: traceMessage(rep, c.traceContext(cmd.cwd))}
	if err := s.send(s.ctx, msg); err != nil {
		slog.Debug("Could not send a late trace", "id", cmd.id, "error", err)
	}
}

// park keeps the commands of the dropped leg s running for grace, waiting
// for a resume on the next connection.
func (c *Client) park(s *session, grace time.Duration) {
	cmds := c.snapshot()
	for _, cmd := range cmds {
		cmd.unlink(s)
	}
	c.mu.Lock()
	c.parkGen++
	gen := c.parkGen
	if c.parkTimer != nil {
		c.parkTimer.Stop()
	}
	c.parkTimer = time.AfterFunc(grace, func() { c.expire(gen) })
	c.mu.Unlock()
	if len(cmds) > 0 {
		slog.Info("Keeping commands for a resume", "count", len(cmds), "grace", grace)
	}
}

func (c *Client) expire(gen uint64) {
	c.mu.Lock()
	if gen != c.parkGen {
		c.mu.Unlock()
		return
	}
	cmds := c.takeAllLocked()
	c.mu.Unlock()
	killEach(cmds, "no resume within the grace period")
}

// resume answers the plugin's resume on s: it forgets every command
// whose exit the plugin confirmed, kills and forgets every command the
// plugin no longer waits for, and sends the rest their missing output and
// exit.
func (c *Client) resume(ctx context.Context, s *session, r *protocol.Resume) {
	want := make(map[string]int64, len(r.Commands))
	order := make([]string, 0, len(r.Commands))
	for _, rc := range r.Commands {
		if _, dup := want[rc.ID]; !dup {
			want[rc.ID] = rc.Offset
			order = append(order, rc.ID)
		}
	}
	held := c.takeAll()
	acked := c.acked.Load()
	for id, cmd := range held {
		if cmd.trim(acked) {
			delete(held, id)
			cmd.forget()
		}
	}
	orphans := map[string]*command{}
	c.mu.Lock()
	for id, cmd := range held {
		if _, ok := want[id]; ok && cmd.canResume(s) {
			c.cmds[id] = cmd
		} else {
			orphans[id] = cmd
		}
	}
	c.mu.Unlock()
	killEach(orphans, "the plugin no longer waits for them")
	for _, id := range order {
		cmd := held[id]
		if cmd == nil {
			s.sendCmd(ctx, protocol.Exit{
				Type: protocol.TypeExit, ID: id, Code: protocol.ExitLost,
				Error: fmt.Sprintf("device %s has no record of this command: its daemon restarted or the resume grace ran out", s.name),
			})
			continue
		}
		if !cmd.canResume(s) {
			s.sendCmd(ctx, protocol.Exit{
				Type: protocol.TypeExit, ID: id, Code: protocol.ExitLost,
				Error: fmt.Sprintf("device %s could not resume the command: the leg did not negotiate kernel input", s.name),
			})
			continue
		}
		cmd.attach(s, want[id])
	}
	if len(order) > 0 {
		slog.Info("Resumed commands", "count", len(order))
	}
}

func (c *Client) kill(id string) {
	c.mu.Lock()
	cmd := c.cmds[id]
	c.mu.Unlock()
	if cmd != nil {
		cmd.kill()
	}
}

// detach lifts the device's own timeout of a running command, which the
// plugin moved to the background (section 4.10).
func (c *Client) detach(id string) {
	c.mu.Lock()
	cmd := c.cmds[id]
	c.mu.Unlock()
	if cmd == nil {
		return
	}
	cmd.mu.Lock()
	p := cmd.proc
	cmd.mu.Unlock()
	if p != nil {
		slog.Debug("Detaching command", "id", id, "pid", p.Pid())
		p.Detach()
	}
}

func (c *Client) finished(cmd *command, exit protocol.Exit) {
	if cmd.finish(exit) {
		c.remove(cmd)
	}
}

func (c *Client) exec(ctx context.Context, s *session, req protocol.Exec) {
	cmd := &command{id: req.ID, link: s, max: c.opts.ResumeBuffer}
	if req.KernelInput {
		cmd.kernel = &kernelInput{leg: s, wake: make(chan struct{}, 1)}
	}
	c.mu.Lock()
	draining := c.draining.Load()
	_, dup := c.cmds[req.ID]
	if !dup && !draining {
		c.cmds[req.ID] = cmd
	}
	c.mu.Unlock()
	if draining {
		s.sendCmd(ctx, protocol.Exit{
			Type: protocol.TypeExit, ID: req.ID, Code: protocol.ExitRefused,
			Error: fmt.Sprintf("device %s refused: it %s", s.name, drainingMessage),
		})
		return
	}
	if dup {
		s.sendCmd(ctx, protocol.Exit{
			Type: protocol.TypeExit, ID: req.ID, Code: protocol.ExitRefused,
			Error: fmt.Sprintf("device %s refused: request id %q is already running", s.name, req.ID),
		})
		return
	}
	refuse := func(msg string) {
		if cmd.kernel != nil {
			cmd.kernel.finish()
		}
		c.finished(cmd, protocol.Exit{Type: protocol.TypeExit, ID: req.ID, Code: protocol.ExitRefused, Error: msg})
	}
	if req.KernelInput && (!s.kernelInput || req.Stdin != nil || req.ID == "") {
		refuse(fmt.Sprintf("device %s refused: kernel input requires a negotiated capability, a command id and no static stdin", s.name))
		return
	}
	cwd, err := c.checkCwd(req.Cwd)
	if err != nil {
		slog.Warn("Refusing command", "id", req.ID, "cwd", req.Cwd, "error", err)
		refuse(fmt.Sprintf("device %s refused: working directory %s", s.name, err))
		return
	}
	cmd.cwd = cwd
	timeout := time.Duration(req.Timeout * float64(time.Second))
	ereq := executor.Request{
		LateTrace: s.lateTrace && req.LateTrace,
		Owner:     ownerOf(req.Owner),
		Cmd:       req.Cmd, Cwd: cwd, Login: req.Login, Timeout: timeout, Stdin: req.Stdin, Env: c.opts.Env, Scope: c.opts.Scope,
	}
	if ereq.LateTrace && req.LateTraceDurable && s.lateTraceAck {
		ereq.LateDevice = s.deviceID
	}
	if ws := c.opts.WinShell; ws != nil {
		ereq.Argv, ereq.Env = ws.Argv, append(append([]string(nil), c.opts.Env...), ws.Env()...)
	}
	var p *executor.Process
	if req.KernelInput {
		ereq.StreamStdin, ereq.Timeout = true, 0
	}
	if sp := c.opts.Spool; sp != nil {
		p, err = sp.Start(req.ID, c.opts.Shell, ereq, cmd.onOutput) //nolint:contextcheck // a command outlives the request
	} else {
		p, err = executor.Start(c.opts.Shell, ereq, cmd.onOutput) //nolint:contextcheck // a command outlives the request; its scope check has its own timeout
	}
	if err != nil {
		refuse(fmt.Sprintf("device %s could not start the command: %s", s.name, err))
		return
	}
	slog.Debug("Started command", "id", req.ID, "pid", p.Pid(), "cwd", cwd, "login", req.Login, "durable", p.Durable())
	cmd.mu.Lock()
	cmd.proc = p
	cmd.mu.Unlock()
	if cmd.kernel != nil {
		cmd.kernel.mu.Lock()
		cmd.kernel.proc = p
		cmd.kernel.mu.Unlock()
		c.wg.Go(func() { cmd.kernel.writeLoop(p.Stdin()) })
	}
	c.wait(ctx, cmd, p)
}

// checkCwd turns the working directory of an exec request into a local
// path inside the roots: on Windows, from the shell's bash path.
func (c *Client) checkCwd(dir string) (string, error) {
	if ws := c.opts.WinShell; ws != nil {
		local, err := ws.FromWire(dir)
		if err != nil {
			return "", err
		}
		dir = local
	}
	return c.opts.Allow.Check(dir)
}

// exitMessage is the exit message of command id that ended with res.
func exitMessage(id string, res executor.Result) protocol.Exit {
	e := protocol.Exit{Type: protocol.TypeExit, ID: id, Code: res.Code, Killed: res.Killed}
	if res.Signal != 0 {
		e.Signal = signalName(res.Signal)
	}
	if res.OOM {
		e.Reason, e.MemoryMax = protocol.ExitReasonOOM, res.MemoryMax
	}
	if res.Note != "" {
		e.Error = res.Note
	}
	return e
}

// completeUTF8 returns the length of the longest prefix of b that does not
// end in the middle of a UTF-8 sequence. Invalid bytes count as complete;
// encoding/json replaces them with U+FFFD.
func completeUTF8(b []byte) int {
	for i := 1; i <= utf8.UTFMax && i <= len(b); i++ {
		if utf8.RuneStart(b[len(b)-i]) {
			if utf8.FullRune(b[len(b)-i:]) {
				return len(b)
			}
			return len(b) - i
		}
	}
	return len(b)
}

// browserStatus sends a BrowserStatus now and each time the extension
// connects or goes away.
func (s *session) browserStatus(ctx context.Context) {
	b := s.c.opts.Browser
	var last protocol.BrowserStatus
	for {
		changed := b.Changed()
		st := protocol.BrowserStatus{Type: protocol.TypeBrowserStatus}
		if h, ok := b.Connected(); ok {
			st.Connected, st.Browser, st.ExtensionVersion = true, h.Browser, h.Version
			st.ExtensionUpdate, st.ExtensionUpdateVersion = h.Update, h.UpdateVersion
			st.ExtensionBuild, st.ExtensionShipped = h.Build, firefox.Build()
			st.ExtensionFeatures, st.ExtensionDev = h.Features, h.Dev
		}
		st.CanStart = s.c.opts.StartBrowser != nil
		if !reflect.DeepEqual(st, last) {
			if err := s.send(ctx, st); err != nil {
				return
			}
			last = st
		}
		select {
		case <-ctx.Done():
			return
		case <-changed:
		}
	}
}

func (s *session) cancelBrowser(id string) {
	s.bmu.Lock()
	cancel := s.calls[id]
	if cancel == nil {
		cancel = s.starts[id]
	}
	s.bmu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// browserCall runs one browser request. Browser requests are never kept
// across a drop: the leg's context ends them, and their results go nowhere.
func (s *session) browserCall(ctx context.Context, req protocol.Browser) {
	fail := func(code, msg string) {
		_ = s.send(ctx, protocol.BrowserResult{Type: protocol.TypeBrowserResult, ID: req.ID, Code: code, Error: msg})
	}
	if !BrowserOps[req.Op] {
		fail(protocol.BrowserRefused, fmt.Sprintf("device %s refused: unknown browser operation %q", s.name, cut(req.Op, 32)))
		return
	}
	timeout := time.Duration(req.Timeout * float64(time.Second))
	if timeout <= 0 {
		timeout = protocol.BrowserDefaultTimeout
	}
	timeout = min(timeout, protocol.BrowserMaxTimeout)
	if !s.c.beginCall() {
		fail(protocol.BrowserRefused, fmt.Sprintf("device %s refused: it %s", s.name, drainingMessage))
		return
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	s.bmu.Lock()
	_, dup := s.calls[req.ID]
	if !dup {
		s.calls[req.ID] = cancel
	}
	s.bmu.Unlock()
	if dup {
		cancel()
		s.c.endCall()
		fail(protocol.BrowserRefused, fmt.Sprintf("device %s refused: request id %q is already running", s.name, req.ID))
		return
	}
	args := req.Args
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	s.wg.Go(func() {
		defer s.c.endCall()
		defer cancel()
		res, err := s.c.browserOp(cctx, req.Op, args)
		s.bmu.Lock()
		delete(s.calls, req.ID)
		s.bmu.Unlock()
		out := protocol.BrowserResult{Type: protocol.TypeBrowserResult, ID: req.ID, OK: err == nil, Result: res}
		var extErr *broker.Error
		var tErr *transfer.RefusedError
		switch {
		case err == nil && len(res) > protocol.MaxBrowserResult:
			out = protocol.BrowserResult{Type: protocol.TypeBrowserResult, ID: req.ID, Code: protocol.BrowserFailed,
				Error: fmt.Sprintf("the %s result is %d bytes, over the %d byte limit", req.Op, len(res), protocol.MaxBrowserResult)}
		case err == nil:
		case errors.Is(err, context.DeadlineExceeded):
			out.Code, out.Error = protocol.BrowserTimeout, fmt.Sprintf("browser operation %s timed out after %s", req.Op, timeout)
		case errors.Is(err, context.Canceled):
			out.Code, out.Error = protocol.BrowserCancelled, "browser operation cancelled"
		case errors.Is(err, broker.ErrNotConnected), errors.Is(err, broker.ErrClosed):
			out.Code, out.Error = protocol.BrowserNotConnected, err.Error()
		case errors.As(err, &extErr) && extErr.Refused(), errors.As(err, &tErr):
			out.Code, out.Error = protocol.BrowserRefused, err.Error()
		default:
			out.Code, out.Error = protocol.BrowserFailed, err.Error()
		}
		_ = s.send(ctx, out)
	})
}

// startPoll is how often browserStart checks for the extension.
const startPoll = 500 * time.Millisecond

// StartCooldown is the least time between two Firefox starts.
const StartCooldown = time.Minute

// startCooldown reserves a Firefox start and returns 0, or returns how
// long to wait before the next one.
func (c *Client) startCooldown() time.Duration {
	c.startMu.Lock()
	defer c.startMu.Unlock()
	if since := time.Since(c.lastStart); !c.lastStart.IsZero() && since < StartCooldown {
		return StartCooldown - since
	}
	c.lastStart = time.Now()
	return 0
}

// browserStart starts Firefox when the extension is not connected and
// waits until it is connected (docs/browser.md section 5.1).
func (s *session) browserStart(ctx context.Context, req protocol.BrowserStart) {
	fail := func(code, msg string) {
		_ = s.send(ctx, protocol.BrowserResult{Type: protocol.TypeBrowserResult, ID: req.ID, Code: code, Error: msg})
	}
	timeout := time.Duration(req.Timeout * float64(time.Second))
	if timeout <= 0 {
		timeout = protocol.BrowserDefaultTimeout
	}
	timeout = min(timeout, protocol.BrowserMaxTimeout)
	if !s.c.beginCall() {
		fail(protocol.BrowserRefused, fmt.Sprintf("device %s refused: it %s", s.name, drainingMessage))
		return
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	s.bmu.Lock()
	if s.starts == nil {
		s.starts = map[string]context.CancelFunc{}
	}
	_, dup := s.starts[req.ID]
	if !dup {
		s.starts[req.ID] = cancel
	}
	s.bmu.Unlock()
	if dup {
		cancel()
		s.c.endCall()
		fail(protocol.BrowserRefused, fmt.Sprintf("device %s refused: request id %q is already running", s.name, req.ID))
		return
	}
	s.wg.Go(func() {
		defer s.c.endCall()
		defer cancel()
		defer func() {
			s.bmu.Lock()
			delete(s.starts, req.ID)
			s.bmu.Unlock()
		}()
		res, code, msg := s.startAndWait(cctx, timeout)
		if code != "" {
			fail(code, msg)
			return
		}
		data, err := json.Marshal(res)
		if err != nil {
			fail(protocol.BrowserFailed, err.Error())
			return
		}
		_ = s.send(ctx, protocol.BrowserResult{Type: protocol.TypeBrowserResult, ID: req.ID, OK: true, Result: data})
	})
}

type startResult struct {
	Started bool `json:"started"`
}

func (s *session) startAndWait(ctx context.Context, timeout time.Duration) (startResult, string, string) {
	b := s.c.opts.Browser
	var res startResult
	if _, ok := b.Connected(); !ok {
		if s.c.opts.StartBrowser == nil {
			return res, protocol.BrowserRefused, fmt.Sprintf("device %s does not start Firefox (browser.start-firefox is "+
				"off); start Firefox on that computer", s.name)
		}
		if wait := s.c.startCooldown(); wait > 0 {
			return res, protocol.BrowserRefused, fmt.Sprintf("device %s started Firefox less than %s ago; wait %s",
				s.name, StartCooldown, wait.Round(time.Second))
		}
		slog.Info("Starting Firefox for the agent")
		if err := s.c.opts.StartBrowser(ctx); err != nil {
			slog.Warn("Could not start Firefox", "error", err)
			return res, protocol.BrowserFailed, fmt.Sprintf("device %s could not start Firefox: %v", s.name, err)
		}
		res.Started = true
	}
	tick := time.NewTicker(startPoll)
	defer tick.Stop()
	for {
		changed := b.Changed()
		if _, connected := b.Connected(); connected {
			return res, "", ""
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return res, protocol.BrowserCancelled, "browser start cancelled"
			}
			return res, protocol.BrowserTimeout, fmt.Sprintf("Firefox did not connect to talaria on %s within %s: "+
				"check that the Talaria extension is installed and enabled in the default Firefox profile", s.name, timeout)
		case <-changed:
		case <-tick.C:
		}
	}
}
