// Package protocol defines the wire names shared by the device client,
// the Talaria hub and the Hermes device plugin. docs/protocol.md is the
// normative description; this package and plugin/device/core.py must agree
// with it, and the contract tests check that they do.
package protocol

import (
	"encoding/json"
	"time"
)

// Version is the newest exec leg protocol version this module speaks, and
// MinVersion the oldest. Version 3 adds resume (docs/protocol.md section
// 4.7). Version 1 was the proof of concept (token in hello, no hub); a
// plugin accepts it only with its dev_static_tokens setting on.
const (
	Version    = 3
	MinVersion = 2
)

// ResumeVersion is the first version that keeps commands across a drop.
const ResumeVersion = 3

// Exec leg message types.
const (
	TypeHello       = "hello"
	TypeExecHandoff = "exec_handoff"
	TypeWelcome     = "welcome"
	TypeExec        = "exec"
	TypeKernelInput = "kernel_input"
	TypeKill        = "kill"
	TypeOutput      = "output"
	TypeExit        = "exit"
	// TypeTrace is the late file tracking report of a command that already
	// exited (section 4.12), on a leg that negotiated CapabilityLateTrace.
	TypeTrace    = "trace"
	TypeTraceAck = "trace_ack"
	TypePing     = "ping"
	TypePong     = "pong"
	// TypeResume is sent by the plugin right after a version 3 welcome.
	TypeResume = "resume"
	// TypeBrowser asks the device to run one browser operation
	// (docs/browser.md). The device answers with exactly one
	// TypeBrowserResult. A Kill with the same ID cancels it. Only on a
	// leg that negotiated CapabilityBrowser.
	TypeBrowser       = "browser"
	TypeBrowserResult = "browser_result"
	// TypeBrowserStatus is sent by the device after the welcome (and the
	// resume) and whenever the browser extension connects or goes away.
	TypeBrowserStatus = "browser_status"
	// TypeBrowserStart asks the device to start the user's Firefox when
	// the extension is not connected, and to wait until it is connected
	// (docs/browser.md section 5.1). The device answers
	// with one TypeBrowserResult with the same ID. Only on a leg that
	// negotiated CapabilityBrowser.
	TypeBrowserStart = "browser_start"
	// TypeMCP asks the device for one operation on an MCP server of its
	// config (section 4.9). The device answers with exactly one
	// TypeMCPResult. A Kill with the same ID cancels it. Only on a leg
	// that negotiated CapabilityMCP.
	TypeMCP       = "mcp"
	TypeMCPResult = "mcp_result"
	// TypeDetach tells the device that the plugin moved a running command
	// to the background: the device stops its own timeout for it (section
	// 4.10). Only on a leg that negotiated CapabilityDetach.
	TypeDetach = "detach"
	// TypeFileStat asks the device for the facts of one file and its first
	// bytes. The device answers with exactly one TypeFileResult. Only on a
	// leg that negotiated CapabilityFileRead.
	TypeFileStat = "file_stat"
	// TypeFileRead asks the device for a window of one file. The device
	// answers with binary frames (FileIDLen id bytes, then file bytes) and
	// then one TypeFileResult. A Kill with the same ID cancels it. Only on
	// a leg that negotiated CapabilityFileRead.
	TypeFileRead   = "file_read"
	TypeFileResult = "file_result"
	// TypeProcOwner asks the device which talaria command scope each of
	// some processes runs in and who started that command (section 4.13).
	// The device answers with exactly one TypeProcOwnerResult. Only on a
	// leg that negotiated CapabilityProcOwner.
	TypeProcOwner       = "proc_owner"
	TypeProcOwnerResult = "proc_owner_result"
	// TypeFileRemove asks the device to remove one file, link or folder
	// tree (docs/protocol.md section 4.14). It needs no command and so no
	// spool folder: it works when the disk is full. The device answers
	// with exactly one TypeFileResult. Only on a leg that negotiated
	// CapabilityFileRemove.
	TypeFileRemove = "file_remove"
	// TypeDisk is the device's report of the free space on the file
	// system that is fullest (section 4.15). It goes device to hub; the
	// hub keeps it and does not forward it.
	TypeDisk = "disk"
)

// Capabilities a device offers in Hello.Capabilities. The plugin answers
// with the ones it accepts in Welcome.Capabilities, and both sides use only
// those. They add messages without a protocol version bump.
const (
	// CapabilityBrowser: the device serves TypeBrowser requests.
	CapabilityBrowser = "browser"
	// CapabilityMCP: the device serves TypeMCP requests for the servers
	// it names in Hello.MCPServers.
	CapabilityMCP = "mcp"
	// CapabilityDetach: the device serves TypeDetach.
	CapabilityDetach      = "detach"
	CapabilityExecHandoff = TypeExecHandoff
	CapabilityKernelInput = TypeKernelInput
	// CapabilityFileRead: the device serves TypeFileStat and TypeFileRead.
	CapabilityFileRead = "file_read"
	// CapabilityCreated is retired: devices from v0.32.24 never offer it.
	// Devices v0.32.18 to v0.32.23 offered it and reported in Exit.Created
	// every path that appeared while a command ran, made by any process;
	// plugins from v0.32.24 ignore that report.
	CapabilityCreated = "created"
	// CapabilityLateTrace: the device may send an exit without a trace for
	// a command whose scope still holds processes (a background job), and
	// the trace later in a TypeTrace message once they ended.
	CapabilityLateTrace    = "late_trace"
	CapabilityLateTraceAck = "late_trace_ack"
	// CapabilityProcOwner: the device serves TypeProcOwner and keeps the
	// owner an Exec carries for as long as a process of its scope runs.
	CapabilityProcOwner = "proc_owner"
	// CapabilityFileRemove: the device serves TypeFileRemove.
	CapabilityFileRemove = "file_remove"
)

// Limits of file reads.
const (
	// FileReadMaxLength is the most bytes one file_read asks for.
	FileReadMaxLength = 16777216
	// FileFrameMax is the most file bytes in one binary frame.
	FileFrameMax = 262144
	// FileIDLen is the length of the request id that starts each binary
	// frame: 32 lowercase hex characters.
	FileIDLen = 32
)

// Error codes in a FileResult.
const (
	// FileNotFound: no such path.
	FileNotFound = "not_found"
	// FileNotRegular: a directory, device, fifo or socket.
	FileNotRegular = "not_regular"
	// FileRefused: outside the device roots, a symbolic link as the last
	// part, or more than one hard link.
	FileRefused = "refused"
	// FileChanged: the file is not the one the stat saw (dev, ino, size or
	// mtime differ).
	FileChanged = "changed"
	// FileFailed: an I/O error, or the device is busy.
	FileFailed = "failed"
	// FileCancelled: a Kill with the same ID stopped it.
	FileCancelled = "cancelled"
)

// Operations of an MCP request.
const (
	// MCPOpList returns the state of every server: {"servers": [...]}.
	MCPOpList = "list"
	// MCPOpTools returns the server's tools/list, every page joined:
	// {"tools": [...]}.
	MCPOpTools = "tools"
	// MCPOpCall runs tools/call and returns the server's CallToolResult.
	MCPOpCall = "call"
)

// Error codes in an MCPResult.
const (
	// MCPUnknownServer: the device config has no server of that name.
	MCPUnknownServer = "unknown_server"
	// MCPUnavailable: the server did not start, or is waiting before it
	// may start again after it failed.
	MCPUnavailable = "unavailable"
	// MCPBusy: the server already runs the most requests the device
	// allows.
	MCPBusy = "busy"
	// MCPTooLarge: the server's answer is larger than MaxMCPResult.
	MCPTooLarge  = "too_large"
	MCPTimeout   = "timeout"
	MCPCancelled = "cancelled"
	// MCPFailed: the server answered with an error, or exited.
	MCPFailed = "failed"
	// MCPRefused: the request was not valid, or the leg has no MCP.
	MCPRefused = "refused"
)

// MCP request limits.
const (
	// MCPDefaultTimeout applies to an MCP request without a timeout, and
	// MCPMaxTimeout caps every request.
	MCPDefaultTimeout = 120 * time.Second
	MCPMaxTimeout     = 3600 * time.Second
	// MaxMCPResult is the largest message the device reads from an MCP
	// server, and so the largest result of an MCPResult.
	MaxMCPResult = 16 << 20
	// MaxMCPRequest is the largest MCP request the device accepts.
	MaxMCPRequest = 4 << 20
)

// Error codes in a BrowserResult.
const (
	BrowserNotConnected = "not_connected"
	BrowserRefused      = "refused"
	BrowserTimeout      = "timeout"
	BrowserCancelled    = "cancelled"
	BrowserFailed       = "failed"
)

// Browser request limits.
const (
	// BrowserDefaultTimeout applies to a Browser request without a
	// timeout, and BrowserMaxTimeout caps every request.
	BrowserDefaultTimeout = 60 * time.Second
	BrowserMaxTimeout     = 300 * time.Second
	// MaxBrowserResult is the largest BrowserResult the device sends. A
	// larger result is answered with BrowserFailed.
	MaxBrowserResult = 16 << 20
)

// WebSocket close codes. The hub relays a backend's close code to the
// device unchanged.
const (
	// CloseUnauthorized: the hub refused the device token, or (dev mode)
	// the plugin refused the static token. The client stops and asks for
	// login.
	CloseUnauthorized = 4401
	// CloseAssertionRefused: the plugin or acp-host refused the hub
	// assertion. The client retries with backoff.
	CloseAssertionRefused = 4403
	// CloseReplaced: a newer connection of the same device took over. The
	// run daemon stops, since another daemon with the same token is live.
	CloseReplaced = 4409
	// CloseUnsupportedVersion: the peer does not speak this version. The
	// client stops.
	CloseUnsupportedVersion = 4426
	// CloseBackendUnavailable: the hub could not reach the backend. The
	// client retries with backoff.
	CloseBackendUnavailable = 4502
	// ClosePingTimeout: no pong within PingTimeout.
	ClosePingTimeout = 4408
	// CloseUnsupportedPlatform: the device runs an OS the plugin does not
	// serve: Windows with a hello.shell that is not git-bash, powershell
	// or wsl, or any Windows device for a plugin without Windows support. The client
	// stops.
	CloseUnsupportedPlatform = 4427
	// CloseServiceRestart: the gateway that holds the plugin is stopping.
	// Its commands cannot be resumed, so the device kills them at once.
	CloseServiceRestart = 1012
)

// Exit codes the plugin and device use besides the command's own.
const (
	ExitRefused = 126
	ExitKilled  = 130
	ExitLost    = 255
)

// Timing on every leg.
const (
	PingInterval = 25 * time.Second
	PingTimeout  = 15 * time.Second
	HelloTimeout = 10 * time.Second
	// DefaultGrace is the plugin's default grace_seconds: how long both
	// sides keep the commands of a dropped version 3 leg for a resume.
	DefaultGrace = 120 * time.Second
)

// ACPBindingMeta is the _meta member that acp-host adds to a session/load
// or session/resume result: {"dir": <dir>}, the session's own binding to the
// connection's device (docs/protocol.md 6.2).
const ACPBindingMeta = "deviceBinding"

// Paths on the backend.
const (
	PluginExecPath = "/api/plugins/device/ws"
	ACPHostPath    = "/acp"
	// ACPHostUsagePath is acp-host's Claude Code usage report (section 13).
	ACPHostUsagePath = "/usage"
)

// Envelope carries the type of a message so it can be decoded in two steps.
type Envelope struct {
	Type string `json:"type"`
}

type ExecHandoff struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Hello is the first message from the device. Version is the oldest
// protocol version the device speaks and MaxVersion the newest (0 means
// Version), so a plugin that reads only Version still finds one it knows.
type Hello struct {
	HandoffID     string   `json:"handoff_id,omitempty"`
	Type          string   `json:"type"`
	Version       int      `json:"version"`
	MaxVersion    int      `json:"max_version,omitempty"`
	Roots         []string `json:"roots"`
	TempDir       string   `json:"tmp_dir"`
	Home          string   `json:"home"`
	Hostname      string   `json:"hostname"`
	OS            string   `json:"os"`
	Arch          string   `json:"arch"`
	Shell         string   `json:"shell"`
	ClientVersion string   `json:"client_version"`
	// Capabilities the device offers, such as CapabilityBrowser.
	Capabilities []string `json:"capabilities,omitempty"`
	// MCPServers names the MCP servers of the device config, with
	// CapabilityMCP.
	MCPServers []string `json:"mcp_servers,omitempty"`
	// Name and Token are sent only to a plugin in dev_static_tokens mode,
	// with no hub in between.
	Name  string `json:"name,omitempty"`
	Token string `json:"token,omitempty"`
}

// Welcome is the plugin's answer to a valid Hello.
type Welcome struct {
	Type          string `json:"type"`
	Version       int    `json:"version"`
	DeviceID      string `json:"device_id"`
	Name          string `json:"name"`
	PingInterval  int    `json:"ping_interval"`
	PluginVersion string `json:"plugin_version"`
	HermesVersion string `json:"hermes_version"`
	// GraceSeconds (version 3) is how long the plugin keeps the commands
	// of a dropped leg for a resume.
	GraceSeconds float64 `json:"grace_seconds,omitempty"`
	// Capabilities are the ones of hello's that the plugin accepts. A
	// plugin that does not know capabilities sends none.
	Capabilities []string `json:"capabilities,omitempty"`
	// HermesImage is the container image the server's Hermes runs, such
	// as registry.example.com/hermes-agent:v0.23.1@sha256:<hex>, when the
	// plugin knows it. chat runs the same build on the device. At most
	// MaxHermesImage bytes.
	HermesImage string `json:"hermes_image,omitempty"`
	// HermesBaseImage is the upstream image that HermesImage builds on,
	// pinned by digest, when HermesImage is a patched build. A device that
	// cannot pull HermesImage runs this one's client instead: patched
	// builds change the server, not the TUI. At most MaxHermesImage bytes.
	HermesBaseImage string `json:"hermes_base_image,omitempty"`
}

// MaxHermesImage is the longest Welcome.HermesImage.
const MaxHermesImage = 512

// Exec asks the device to run Cmd with the shell in Cwd.
type Exec struct {
	Type        string  `json:"type"`
	ID          string  `json:"id"`
	Cmd         string  `json:"cmd"`
	Cwd         string  `json:"cwd"`
	Login       bool    `json:"login"`
	Timeout     float64 `json:"timeout"`
	Stdin       *string `json:"stdin,omitempty"`
	KernelInput bool    `json:"kernel_input,omitempty"`
	// Track is retired with CapabilityCreated; plugins from v0.32.24 never
	// send it and devices ignore it.
	Track []string `json:"track,omitempty"`
	// LateTrace asks the device to keep the command's file watch while
	// processes of its scope outlive it, and send the trace later in a
	// TypeTrace message. Only on a leg that negotiated CapabilityLateTrace.
	LateTrace        bool `json:"late_trace,omitempty"`
	LateTraceDurable bool `json:"late_trace_durable,omitempty"`
	// Owner says who started the command: the chat, the agent and the
	// session. The device keeps it with the command's scope (section 4.13).
	Owner *Owner `json:"owner,omitempty"`
}

// KernelInput delivers bytes to the stdin of a streaming Exec.
type KernelInput struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Data string `json:"data"`
}

const MaxKernelInput = 4 << 20

// Owner is who started a command. Chat is the key every agent of a chat
// shares, By the subagent id of the agent (or the chat key for the chat's
// own agent), Session the agent's session id. Each is at most MaxOwnerField
// bytes.
type Owner struct {
	Chat    string `json:"chat,omitempty"`
	By      string `json:"by,omitempty"`
	Session string `json:"session,omitempty"`
}

// MaxOwnerField is the longest Owner field; the device drops a longer one.
const MaxOwnerField = 200

// MaxProcOwnerPids is the most processes one ProcOwner asks about.
const MaxProcOwnerPids = 64

// ProcOwner asks for the command scope and owner of each of PIDs.
type ProcOwner struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	PIDs []int  `json:"pids"`
}

// ProcOwnerRow answers for one process. Unit is empty when the process runs
// in no talaria command scope (or is gone); the owner fields are empty when
// the scope has no recorded owner (it began before owners were recorded).
type ProcOwnerRow struct {
	PID     int    `json:"pid"`
	Unit    string `json:"unit,omitempty"`
	Chat    string `json:"chat,omitempty"`
	By      string `json:"by,omitempty"`
	Session string `json:"session,omitempty"`
}

// ProcOwnerResult answers a ProcOwner. Code is set when OK is false.
type ProcOwnerResult struct {
	Type  string         `json:"type"`
	ID    string         `json:"id"`
	OK    bool           `json:"ok"`
	Procs []ProcOwnerRow `json:"procs,omitempty"`
	Code  string         `json:"code,omitempty"`
	Error string         `json:"error,omitempty"`
}

// Kill asks the device to stop the command started by the Exec with ID.
type Kill struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Detach lifts the device's own timeout of the running command ID.
type Detach struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Output is a chunk of merged stdout and stderr. Offset (version 3) is the
// byte offset of Data's first byte in the command's output.
type Output struct {
	Type   string `json:"type"`
	ID     string `json:"id"`
	Data   string `json:"data"`
	Offset int64  `json:"offset"`
}

// Exit reports how a command ended. Error is set when the device refused
// or could not start the command. Signal names the signal that ended the
// command's shell, such as SIGKILL. Reason is ExitReasonOOM when the
// kernel's OOM killer ended the command; MemoryMax is its cap in bytes, if
// it had one.
type Exit struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	Code      int    `json:"code"`
	Killed    bool   `json:"killed,omitempty"`
	Error     string `json:"error,omitempty"`
	Signal    string `json:"signal,omitempty"`
	Reason    string `json:"reason,omitempty"`
	MemoryMax int64  `json:"memory_max,omitempty"`
	// Created and CreatedMore are retired with CapabilityCreated: devices
	// from v0.32.24 never set them and plugins ignore them.
	Created     []CreatedPath `json:"created,omitempty"`
	CreatedMore int           `json:"created_more,omitempty"`
	// Trace is what the optional file tracking service saw the command
	// create (section 4.12); nil when the command was not traced.
	Trace *Trace `json:"trace,omitempty"`
}

// LateTrace is the trace of a command whose exit was sent without one.
type LateTrace struct {
	Type  string `json:"type"`
	ID    string `json:"id"`
	Trace *Trace `json:"trace"`
	Ack   bool   `json:"ack,omitempty"`
}

type TraceAck struct {
	Type string `json:"type"`
	ID   string `json:"id"`
}

// Trace is the file tracking report of one command.
type Trace struct {
	// Mode is the service's kernel hook: lsm or fentry.
	Mode string `json:"mode"`
	// Created holds the top-most created paths that existed when the
	// command ended.
	Created []TracedPath `json:"created"`
	// Vanished holds the top-most paths the command made and removed
	// again before it ended: gone, so with no size, but the proof that
	// the command's own processes made them.
	Vanished []VanishedPath `json:"vanished,omitempty"`
	// More counts the top paths left out past MaxTracedPaths.
	More int `json:"more,omitempty"`
	// Lost counts the events the service lost; Incomplete is true when
	// the trace may miss paths for any reason.
	Lost       uint64 `json:"lost,omitempty"`
	Incomplete bool   `json:"incomplete,omitempty"`
}

// MaxTracedPaths is the most entries of Trace.Created.
const MaxTracedPaths = 500

// TracedPath is one created path of a Trace.
type TracedPath struct {
	Path string `json:"path"`
	Dir  bool   `json:"dir,omitempty"`
	Size int64  `json:"size"`
	// UID is the user that created the path; 0 for root and sudo.
	UID uint32 `json:"uid"`
	// Sudo is true when the path or anything created in it belongs to a
	// user other than the device's, so deleting it needs root.
	Sudo bool `json:"sudo,omitempty"`
}

// VanishedPath is one path of Trace.Vanished.
type VanishedPath struct {
	Path string `json:"path"`
	// UID is the user that made the path; 0 for root and sudo.
	UID uint32 `json:"uid"`
}

// CreatedPath is one entry of the retired Exit.Created report.
type CreatedPath struct {
	Path   string `json:"path"`
	Dir    bool   `json:"dir,omitempty"`
	Size   int64  `json:"size"`
	Shared bool   `json:"shared,omitempty"`
}

// ExitReasonOOM is the exit reason of a command that the kernel's OOM
// killer ended, because it used more memory than its cap or because the
// computer ran out of memory.
const ExitReasonOOM = "oom"

// Ping and Pong are the application-level liveness check that crosses the
// hub. Pong echoes Ping's Seq.
type Ping struct {
	Type string `json:"type"`
	Seq  int64  `json:"seq"`
}

// DiskFree is the device's report of the free space on the file system
// with the lowest share of free space among those that hold its home, its
// command spool and its allowed roots (TypeDisk). Free counts what the
// device's user can use. Path is the path that was measured.
type DiskFree struct {
	Type  string `json:"type"`
	Path  string `json:"path"`
	Free  uint64 `json:"free"`
	Total uint64 `json:"total"`
}

// Resume (version 3) lists the commands the plugin still waits for after a
// reconnect, each with the number of output bytes it already has.
type Resume struct {
	Type     string          `json:"type"`
	Commands []ResumeCommand `json:"commands"`
}

// ResumeCommand is one command of a Resume.
type ResumeCommand struct {
	ID     string `json:"id"`
	Offset int64  `json:"offset"`
}

// Browser asks the device to run Op with Args in the user's browser.
type Browser struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Op      string          `json:"op"`
	Args    json.RawMessage `json:"args,omitempty"`
	Timeout float64         `json:"timeout"`
}

// BrowserResult answers a Browser request. Code is set when OK is false.
type BrowserResult struct {
	Type   string          `json:"type"`
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Code   string          `json:"code,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// BrowserStatus reports whether the browser extension is connected.
type BrowserStatus struct {
	Type             string `json:"type"`
	Connected        bool   `json:"connected"`
	Browser          string `json:"browser,omitempty"`
	ExtensionVersion string `json:"extension_version,omitempty"`
	// ExtensionUpdate is how the extension's own update stands: "checking",
	// "current", "pending", "throttled", "error" or "manual"; empty when the
	// extension does not report it. ExtensionUpdateVersion is the version
	// that waits when it is "pending".
	ExtensionUpdate        string `json:"extension_update,omitempty"`
	ExtensionUpdateVersion string `json:"extension_update_version,omitempty"`
	// ExtensionBuild is the digest of the connected extension's files and
	// ExtensionShipped the digest of the extension this daemon ships. They
	// differ when Firefox runs an older extension than the daemon's.
	ExtensionBuild   string `json:"extension_build,omitempty"`
	ExtensionShipped string `json:"extension_shipped,omitempty"`
	// ExtensionFeatures are the named capabilities the extension reports in
	// its hello. Empty from an older extension, which the plugin maps by its
	// version.
	ExtensionFeatures []string `json:"extension_features,omitempty"`
	// ExtensionDev: the connected extension is a development build
	// (unpacked or temporary), not a release; its version is the source
	// template's and says nothing about updates.
	ExtensionDev bool `json:"extension_dev,omitempty"`
	// CanStart: the device can start Firefox on a TypeBrowserStart.
	CanStart bool `json:"can_start,omitempty"`
}

// BrowserStart asks the device to start Firefox. Timeout is in seconds,
// as in Browser.
type BrowserStart struct {
	Type    string  `json:"type"`
	ID      string  `json:"id"`
	Timeout float64 `json:"timeout"`
}

// MCP asks the device for one operation on an MCP server (section 4.9).
// Server and Tool name the server and, for MCPOpCall, the tool;
// Arguments is the tool's arguments object.
type MCP struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Op        string          `json:"op"`
	Server    string          `json:"server,omitempty"`
	Tool      string          `json:"tool,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Timeout   float64         `json:"timeout"`
}

// MCPResult answers an MCP request. Code is set when OK is false.
type MCPResult struct {
	Type   string          `json:"type"`
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Code   string          `json:"code,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// FileStat asks for the facts of the file at Path (an absolute, clean
// path).
type FileStat struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Path string `json:"path"`
}

// FileRemove asks the device to remove Path (an absolute, clean path): a
// file or link, or a folder with everything in it. A link is removed, not
// what it points to. A path that is already gone is a success.
type FileRemove struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Path string `json:"path"`
}

// FileRead asks for Length bytes of Path from Offset. Dev, Ino, Size and
// MTimeNS are the ones the file_stat returned; the read fails with
// FileChanged when the file differs. A zero Dev and Ino mean unknown, and
// only Size and MTimeNS are compared.
type FileRead struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Path    string `json:"path"`
	Offset  int64  `json:"offset"`
	Length  int64  `json:"length"`
	Dev     uint64 `json:"dev"`
	Ino     uint64 `json:"ino"`
	Size    int64  `json:"size"`
	MTimeNS int64  `json:"mtime_ns"`
}

// FileResult answers a FileStat or FileRead. Code is set when OK is
// false. Result of a stat is {"real","size","mtime_ns","dev","ino",
// "head"}; of a read, {"bytes"}.
type FileResult struct {
	Type   string          `json:"type"`
	ID     string          `json:"id"`
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Code   string          `json:"code,omitempty"`
	Error  string          `json:"error,omitempty"`
}
