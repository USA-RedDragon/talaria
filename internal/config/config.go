// Package config holds the configuration of every talaria subcommand.
package config

//go:generate go tool configulator -type Config

import (
	"errors"
	"fmt"
	"math"
	"net"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/USA-RedDragon/talaria/internal/mcp"
	"github.com/USA-RedDragon/talaria/logingrant"
)

// Hub is where the device connects.
type Hub struct {
	URL       string `name:"url" description:"Base URL of the Talaria hub, for example https://hub.example.com. Needed by login, run, chat and acp"`
	Token     string `name:"token" secret:"true" description:"Device token for run, instead of the one login stored, for a service device such as the sandbox pod. Wins over hub.token-file and the token store"`
	TokenFile string `name:"token-file" description:"File holding only the device token for run, for example a mounted Kubernetes secret. Must not be readable by others. Wins over the token store"`
}

// Store is where the device keeps its token and daemon state.
type Store struct {
	Keyring   bool   `name:"keyring" default:"true" description:"Keep the device token in the OS keyring when one is available"`
	TokenFile string `name:"token-file" description:"File (mode 0600) for the device token when the keyring is off or unavailable. Defaults to token in the state directory"`
	StateDir  string `name:"state-dir" description:"Directory for the token file and the daemon's state file. Defaults to talaria in the user config directory"`
}

// Device is what the run daemon lets the agent use on this device.
type Device struct {
	Roots        []string      `name:"roots" description:"Absolute directories commands may run in. A command whose working directory is outside all of them is refused. Defaults to the home directory"`
	TempDir      string        `name:"tmp-dir" description:"Directory the agent uses on this device for its shell snapshot files. Defaults to the tmp folder of the state directory"`
	Shell        string        `name:"shell" default:"bash" description:"Shell used to run commands. On Windows: git-bash (Git for Windows' bash), powershell (pwsh when installed, else Windows PowerShell; needs Git Bash too, for the file tools) or wsl (bash in a WSL distribution); bash there picks Git Bash, else WSL"`
	WSLDistro    string        `name:"wsl-distro" description:"WSL distribution for device.shell wsl on Windows. Defaults to WSL's default distribution"`
	ResumeBuffer int           `name:"resume-buffer" default:"1048576" description:"Most output bytes per command that run keeps for a resume of the exec leg until the plugin confirms them. Older output of a command is dropped, and the plugin shows the gap"`
	MaxGrace     time.Duration `name:"max-grace" default:"10m" description:"Longest time run keeps commands running after the exec leg drops, waiting for a resume. The plugin's grace_seconds applies when it is shorter"`
	// CommandMemoryMax is parsed by CommandMemory.
	CommandMemoryMax string `name:"command-memory-max" default:"off" description:"Memory cap of each agent command, as bytes or with a K, M, G or T suffix (powers of 1024), for example 4G. Default off: no cap. On Linux with a systemd user manager, run starts each command in a systemd scope of its own, so an out-of-memory kill ends only that command and not the daemon, and with a size here the scope has that MemoryMax and the agent is told when a command used more. off, 0 and auto (the old default, now the same as off) set no cap. No effect on macOS"`
	// CommandTasksMax is parsed by CommandTasks.
	CommandTasksMax string `name:"command-tasks-max" default:"16384" description:"Most tasks (processes and threads) in each agent command, as a number, for example 4096. Default 16384, enough for a build of dozens of parallel jobs (a release build of 380 crates at -j32 peaked at 346) while a fork bomb still stops. On Linux with a systemd user manager each command runs in a systemd scope of its own, and a number here is that scope's TasksMax. It does not copy the TasksMax of the talaria service. off and 0 make talaria set no limit, so the user manager's own default applies (DefaultTasksMax, 15% of the kernel's thread limit unless you changed it). No effect on macOS"`
}

// Gateway is the run daemon's loopback splice that chat points the local
// Hermes TUI at.
type Gateway struct {
	Listen string `name:"listen" default:"127.0.0.1:0" description:"Loopback address of the chat splice. Port 0 picks a free port"`
	Splice bool   `name:"splice" default:"true" description:"Run the chat splice in run. false (or run --no-splice) runs only the exec leg: no listener, no daemon state file and no whoami call, for a headless service device such as the sandbox pod"`
}

// Chat runs the local Hermes TUI.
type Chat struct {
	Managed    bool   `name:"managed" default:"true" description:"On Linux, run the exact agent build the server runs: run fetches it from the server's container image by digest when the server reports one, verifies it and keeps it in chat.managed-dir. false, or no image from the server, runs chat.hermes instead"`
	ManagedDir string `name:"managed-dir" description:"Directory for the managed agent builds and their own home. Defaults to talaria/hermes in the user cache directory"`
	Hermes     string `name:"hermes" default:"hermes" description:"Local agent launcher (Hermes Agent) when chat.managed is off or the server reports no image. It must be the same release as the server's agent"`
}

// ACPHost is the in-pod ACP process host.
type ACPHost struct {
	Listen           string `name:"listen" default:":9130" description:"Address the ACP host listens on. Only the Talaria hub may reach it"`
	BackendID        string `name:"backend-id" description:"This backend's id, the aud the hub puts in its assertions. Needed by acp-host"`
	HubPublicKey     string `name:"hub-public-key" description:"Hub Ed25519 public keys: PEM PUBLIC KEY blocks or base64 lines of the raw 32 bytes"`
	HubPublicKeyFile string `name:"hub-public-key-file" description:"File holding the hub public keys, in the same format as hub-public-key"`
	Hermes           string `name:"hermes" default:"hermes" description:"Hermes launcher that the host runs as <hermes> acp for each connection"`
	Placeholder      string `name:"placeholder" description:"Server directory that stands in for the device directory in ACP session cwds. Must match the device plugin's placeholder. Needed by acp-host"`
	MaxProcesses     int    `name:"max-processes" default:"8" description:"Most hermes acp processes the host runs at once"`
	BindingsFile     string `name:"bindings-file" description:"Bindings file the device plugin writes. Defaults to device/bindings.json in $HERMES_HOME"`
	GatewayHealthURL string `name:"gateway-health-url" default:"http://127.0.0.1:9120/api/health" description:"Health URL of the pod's Hermes gateway. The host starts hermes acp only while it answers, because hermes acp starts a gateway of its own when none runs. Empty turns the check off"`
}

// Browser is Firefox browser control (docs/browser.md).
type Browser struct {
	Enabled          bool              `name:"enabled" default:"false" description:"Serve the Talaria Firefox extension on a private socket in the state directory and offer browser control to the plugin, so the agent can use tabs in its tab group. Run talaria browser install once"`
	AllowHosts       []string          `name:"allow-hosts" description:"Loopback or private network host names the agent may open. All other loopback, private, link-local and CGNAT addresses are blocked in agent tabs"`
	ConfirmHosts     []string          `name:"confirm-hosts" description:"Sites where every click and every Enter or Space key press needs your approval on a card only you can answer, and scripts may only read. Allow once covers one action; Allow in this chat and Always allow cover that site from then on, and Always also covers scheduled runs. Host names; each covers its subdomains. The plugin cannot change this list"`
	AutologinHosts   []string          `name:"autologin-hosts" description:"Exact host names where browser_login may submit the login form that Firefox fills from its own saved login, so a scheduled job can sign in without the agent seeing the password. Only https pages whose top-level host is listed; no subdomains. Scripts are refused there, and clicks, typing, key presses and screenshots on its login pages. Example: login.example.com. The plugin cannot change this list. Hosts the user allows on a hub card are added at run time as revocable sign-in grants"`
	AutologinMethods map[string]string `name:"autologin-methods" description:"Per autologin host, the visible text of the sign-in method button that browser_login clicks when the page shows a method picker instead of a password form, such as login.example.com: Password. The button whose text is that label, or starts with it and a description, is clicked, only on a host in autologin-hosts and only while the page has no password field. Passkey and push approval methods are never chosen for you. Config file only. The plugin cannot change this"`
	StartFirefox     bool              `name:"start-firefox" default:"true" description:"Let the agent start Firefox, with the user's default profile, in the user's graphical session when the extension is not connected, so a scheduled job works after Firefox was closed. Not used with headless"`
	Headless         bool              `name:"headless" default:"false" description:"Run a Firefox of the daemon's own with no display, on a profile of its own, with the Talaria extension installed in it, and keep it running (docs/browser.md section 5.2). For a device that has no desktop, such as the sandbox image, which turns it on. Needs browser.enabled. It replaces start-firefox, and the profile holds only the logins of that device"`
	ProfileDir       string            `name:"profile-dir" description:"Where the headless Firefox keeps its profile, so cookies and logins survive restarts. Default: firefox-profile in the state directory"`
	FirefoxCommand   string            `name:"firefox-command" default:"firefox" description:"Command that starts Firefox for start-firefox: a name on PATH or an absolute path"`
}

// MCP is the MCP servers the agent may use on this device
// (docs/protocol.md section 4.9).
type MCP struct {
	Servers     map[string]MCPServer `name:"servers" description:"MCP servers the agent may use on this device, by name: lowercase letters, digits, - and _, at most 32 characters. Each one runs on this device with stdio, started on first use. Only servers listed here can run. Config file only"`
	IdleTimeout time.Duration        `name:"idle-timeout" default:"1h" description:"Stop an MCP server after this long without a request. It starts again on the next request, without its earlier state. 0 keeps it running until run stops"`
}

// MCPServer is one MCP server that runs on this device.
type MCPServer struct {
	Command string            `name:"command" description:"Program to run, a path or a name looked up in the daemon's PATH. Needed"`
	Args    []string          `name:"args" description:"Arguments of the program"`
	Env     map[string]string `name:"env" secret:"true" description:"Environment variables added to the daemon's environment for this server"`
	Dir     string            `name:"dir" description:"Absolute working directory. Defaults to $HOME"`
	// IdleTimeout overrides mcp.idle-timeout for this server; nil uses it.
	IdleTimeout *time.Duration `name:"idle-timeout" description:"Stop this server after this long without a request, instead of mcp.idle-timeout. 0 keeps it running until run stops"`
}

// Reconnect controls the backoff between connection attempts.
type Reconnect struct {
	MinBackoff time.Duration `name:"min-backoff" default:"1s" description:"First delay after a lost connection"`
	MaxBackoff time.Duration `name:"max-backoff" default:"30s" description:"Longest delay between attempts"`
}

// Update is how run keeps talaria up to date (README, Updates).
type Update struct {
	Auto     bool          `name:"auto" default:"true" description:"Let run install new releases by itself: it checks GitHub, verifies the release like talaria update, waits until no browser operation, MCP call or chat runs (commands keep running across the restart where they can, else it waits for them too), and exits so the service restarts it. Only when the talaria service runs it and the device token comes from login, so never on a service device that uses hub.token or hub.token-file. The sandbox and device images turn it off"`
	Interval time.Duration `name:"interval" default:"6h" description:"Time between release checks of run, with up to 10% jitter. At least 1h"`
}

// Usage is the Claude Code token count that run and acp-host send to the
// hub (docs/protocol.md section 7).
type Usage struct {
	Enabled           *bool    `name:"enabled" description:"Count the tokens Claude Code used here and send the counts to the hub: only token counts, model names, account ids, the signed-in account's email and project folder names, never what was said. Unset: on for run, except in a container, and on for acp-host"`
	ClaudeDirs        []string `name:"claude-dirs" description:"More Claude Code config directories (CLAUDE_CONFIG_DIR values) to count, besides $CLAUDE_CONFIG_DIR or ~/.claude"`
	HermesAccountsDir string   `name:"hermes-accounts-dir" description:"acp-host: directory of the per-account Claude Code directories. Defaults to $CLAUDE_ACCOUNTS_ROOT, else claude in $HERMES_HOME"`
	StateFile         string   `name:"state-file" description:"File that keeps what was counted across restarts. Defaults to claude-usage.gob in the state directory for run, and device/claude-usage.gob in $HERMES_HOME for acp-host"`
}

// Fstrack is file tracking: which files each agent command creates, from
// the optional root service that talaria fstrack install sets up.
type Fstrack struct {
	Enabled     bool   `name:"enabled" default:"true" description:"Ask the file tracking service which files each agent command created, when you installed it with talaria fstrack install. Without the service, or with false, talaria counts only what the file tools wrote and the paths a command names (mkdir, -o, > and the like)"`
	Socket      string `name:"socket" default:"/run/talaria-fstrack/fstrack.sock" description:"Socket of the file tracking service"`
	Mode        string `name:"mode" default:"auto" description:"Service only: how the service hooks the kernel. auto uses BPF LSM when the kernel runs it (bpf in /sys/kernel/security/lsm), else fentry on the same security functions; lsm or fentry force one"`
	RingSizeMiB uint32 `name:"ring-size-mib" default:"64" description:"Service only: size of the kernel buffer for events not read yet, in MiB, a power of two from 1 to 1024. Events that do not fit are lost and the command's report says it is incomplete"`
}

// Config is the configuration of every subcommand.
type Config struct {
	LogLevel     string        `name:"log-level" default:"info" description:"Log level: debug, info, warn or error"`
	PingInterval time.Duration `name:"ping-interval" default:"25s" description:"Interval of WebSocket pings on every leg. Must be from 5s to 30s"`
	Hub          Hub           `name:"hub"`
	Store        Store         `name:"store"`
	Device       Device        `name:"device"`
	Gateway      Gateway       `name:"gateway"`
	Chat         Chat          `name:"chat"`
	ACPHost      ACPHost       `name:"acp-host"`
	Reconnect    Reconnect     `name:"reconnect"`
	Browser      Browser       `name:"browser"`
	MCP          MCP           `name:"mcp"`
	Update       Update        `name:"update"`
	Usage        Usage         `name:"usage"`
	Fstrack      Fstrack       `name:"fstrack"`
}

// Validation errors.
var (
	ErrInvalidLogLevel = errors.New("invalid log level")
	ErrInvalidHubURL   = errors.New("hub.url must be an http:// or https:// URL with a host")
	ErrRelativePath    = errors.New("must be an absolute path")
	ErrBackoff         = errors.New("reconnect.min-backoff must be positive and not above reconnect.max-backoff")
	ErrPingInterval    = errors.New("ping-interval must be from 5s to 30s")
	ErrNotLoopback     = errors.New("gateway.listen must be a loopback address")
	ErrMissing         = errors.New("missing setting")
	ErrMaxProcesses    = errors.New("acp-host.max-processes must be at least 1")
	ErrResume          = errors.New("device.resume-buffer must be at least 4096 and device.max-grace must not be negative")
	ErrAutologinMethod = errors.New("invalid browser.autologin-methods entry")
	ErrMCPServer       = errors.New("invalid mcp.servers entry")
	ErrUpdateInterval  = errors.New("update.interval must be at least 1h")
	ErrMemorySize      = errors.New("device.command-memory-max must be off, 0, auto, or a size such as 4G")
	ErrTasksMax        = errors.New("device.command-tasks-max must be off, 0, or a number of tasks of at least 64")
	ErrFstrackMode     = errors.New("fstrack.mode must be auto, lsm or fentry")
	ErrFstrackRing     = errors.New("fstrack.ring-size-mib must be a power of two from 1 to 1024")
)

// Validate checks what the tags can't. Settings only some subcommands need
// are checked by the For* methods.
func (c Config) Validate() error {
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return ErrInvalidLogLevel
	}
	if c.PingInterval < 5*time.Second || c.PingInterval > 30*time.Second {
		return ErrPingInterval
	}
	if c.Hub.URL != "" {
		if err := checkHubURL(c.Hub.URL); err != nil {
			return err
		}
	}
	for i, r := range c.Device.Roots {
		if !filepath.IsAbs(r) {
			return fmt.Errorf("device.roots[%d] %q: %w", i, r, ErrRelativePath)
		}
	}
	for name, p := range map[string]string{
		"device.tmp-dir": c.Device.TempDir, "store.token-file": c.Store.TokenFile, "store.state-dir": c.Store.StateDir,
		"hub.token-file":       c.Hub.TokenFile,
		"acp-host.placeholder": c.ACPHost.Placeholder, "acp-host.bindings-file": c.ACPHost.BindingsFile,
		"chat.managed-dir":          c.Chat.ManagedDir,
		"usage.hermes-accounts-dir": c.Usage.HermesAccountsDir, "usage.state-file": c.Usage.StateFile,
	} {
		if p != "" && !filepath.IsAbs(p) {
			return fmt.Errorf("%s %q: %w", name, p, ErrRelativePath)
		}
	}
	for i, d := range c.Usage.ClaudeDirs {
		if !filepath.IsAbs(d) {
			return fmt.Errorf("usage.claude-dirs[%d] %q: %w", i, d, ErrRelativePath)
		}
	}
	switch c.Fstrack.Mode {
	case autoValue, "lsm", "fentry":
	default:
		return ErrFstrackMode
	}
	if r := c.Fstrack.RingSizeMiB; r == 0 || r > 1024 || r&(r-1) != 0 {
		return ErrFstrackRing
	}
	// The service runs on Linux only, so its socket is a slash path on
	// every system.
	if !path.IsAbs(c.Fstrack.Socket) {
		return fmt.Errorf("fstrack.socket %q: %w", c.Fstrack.Socket, ErrRelativePath)
	}
	if c.Reconnect.MinBackoff <= 0 || c.Reconnect.MinBackoff > c.Reconnect.MaxBackoff {
		return ErrBackoff
	}
	if c.ACPHost.MaxProcesses < 1 {
		return ErrMaxProcesses
	}
	if c.Device.ResumeBuffer < 4096 || c.Device.MaxGrace < 0 {
		return ErrResume
	}
	if _, err := c.Device.CommandTasks(); err != nil {
		return err
	}
	if _, err := c.Device.CommandMemory(); err != nil {
		return err
	}
	if c.Update.Interval < time.Hour {
		return ErrUpdateInterval
	}
	if err := c.MCP.validate(); err != nil {
		return err
	}
	if err := c.Browser.validateMethods(); err != nil {
		return err
	}
	return checkLoopback(c.Gateway.Listen)
}

func checkHubURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ErrInvalidHubURL
	}
	return nil
}

func checkLoopback(addr string) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("gateway.listen %q: %w", addr, err)
	}
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return ErrNotLoopback
	}
	return nil
}

// ForHub checks the settings every subcommand that talks to the hub needs.
func (c Config) ForHub() error {
	if c.Hub.URL == "" {
		return fmt.Errorf("%w: hub.url", ErrMissing)
	}
	return nil
}

// ForRun checks the settings the run daemon needs.
func (c Config) ForRun() error {
	if err := c.ForHub(); err != nil {
		return err
	}
	return nil
}

// ErrNoHomeRoot is returned when device.roots is unset and the home
// directory cannot stand in for it.
var ErrNoHomeRoot = errors.New("device.roots is unset and the home directory cannot be the default; set device.roots")

// Roots returns device.roots, or the home directory that home returns when
// device.roots is unset. A home of / is refused: it would allow every
// directory.
func (c Config) Roots(home func() (string, error)) ([]string, error) {
	if len(c.Device.Roots) > 0 {
		return c.Device.Roots, nil
	}
	h, err := home()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNoHomeRoot, err)
	}
	if !filepath.IsAbs(h) || filepath.Clean(h) == "/" {
		return nil, fmt.Errorf("%w: home is %q", ErrNoHomeRoot, h)
	}
	return []string{filepath.Clean(h)}, nil
}

// ForACPHost checks the settings acp-host needs.
func (c Config) ForACPHost() error {
	switch {
	case c.ACPHost.BackendID == "":
		return fmt.Errorf("%w: acp-host.backend-id", ErrMissing)
	case c.ACPHost.Placeholder == "":
		return fmt.Errorf("%w: acp-host.placeholder", ErrMissing)
	case c.ACPHost.HubPublicKey == "" && c.ACPHost.HubPublicKeyFile == "":
		return fmt.Errorf("%w: acp-host.hub-public-key or acp-host.hub-public-key-file", ErrMissing)
	}
	return nil
}

func (m MCP) validate() error {
	if m.IdleTimeout < 0 {
		return fmt.Errorf("%w: mcp.idle-timeout must not be negative", ErrMCPServer)
	}
	for name, srv := range m.Servers {
		switch {
		case !mcp.NameRE.MatchString(name):
			return fmt.Errorf("%w: name %q must be lowercase letters, digits, - and _, at most 32 characters", ErrMCPServer, name)
		case strings.TrimSpace(srv.Command) == "":
			return fmt.Errorf("%w: mcp.servers.%s.command is empty", ErrMCPServer, name)
		case srv.Dir != "" && !filepath.IsAbs(srv.Dir):
			return fmt.Errorf("%w: mcp.servers.%s.dir %q: %w", ErrMCPServer, name, srv.Dir, ErrRelativePath)
		case srv.IdleTimeout != nil && *srv.IdleTimeout < 0:
			return fmt.Errorf("%w: mcp.servers.%s.idle-timeout must not be negative", ErrMCPServer, name)
		}
		for k := range srv.Env {
			if k == "" || strings.ContainsAny(k, "=\x00") {
				return fmt.Errorf("%w: mcp.servers.%s.env has an invalid name %q", ErrMCPServer, name, k)
			}
		}
	}
	return nil
}

// refusedMethodRE matches sign-in method labels that browser_login never
// clicks: passkeys, security keys and anything that waits for the user on
// another device. The extension checks the same words.
var refusedMethodRE = regexp.MustCompile("(?i)" + RefusedMethodPattern)

// RefusedMethodPattern is the pattern of refusedMethodRE without its flags,
// the one sign-in grants use. extension/firefox/background.js must carry the
// same pattern.
const RefusedMethodPattern = logingrant.RefusedMethodPattern

// validateMethods checks browser.autologin-methods: every host is in
// browser.autologin-hosts, every label is short visible text, and no label
// names a passkey or an approval on another device.
func (b Browser) validateMethods() error {
	listed := map[string]bool{}
	for _, h := range b.AutologinHosts {
		listed[strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))] = true
	}
	for host, label := range b.AutologinMethods {
		key := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
		switch {
		case !listed[key]:
			return fmt.Errorf("%w: %q is not in browser.autologin-hosts", ErrAutologinMethod, host)
		case strings.TrimSpace(label) == "" || len([]rune(label)) > 80:
			return fmt.Errorf("%w: the label for %q must be 1 to 80 characters", ErrAutologinMethod, host)
		case refusedMethodRE.MatchString(label):
			return fmt.Errorf("%w: %q for %q names a passkey or an approval on another device, which browser_login never chooses", ErrAutologinMethod, label, host)
		}
	}
	return nil
}

// MinCommandMemory is the smallest command memory cap that
// device.command-memory-max accepts.
const MinCommandMemory = 16 << 20

// CommandMemory parses device.command-memory-max. It returns 0 for no cap
// (off, 0, and auto, which an earlier release made the default), and
// otherwise the cap in bytes.
func (d Device) CommandMemory() (int64, error) {
	v := strings.TrimSpace(strings.ToLower(d.CommandMemoryMax))
	switch v {
	case offValue, "0", autoValue:
		return 0, nil
	}
	shift := 0
	num := strings.TrimSuffix(strings.TrimSuffix(v, "b"), "i")
	if num != "" {
		if i := strings.IndexByte("kmgt", num[len(num)-1]); i >= 0 {
			shift = 10 * (i + 1)
			num = num[:len(num)-1]
		}
	}
	n, perr := strconv.ParseInt(num, 10, 64)
	if perr != nil || n < 0 || n > math.MaxInt64>>shift || n<<shift < MinCommandMemory {
		return 0, fmt.Errorf("%w (at least 16M): %q", ErrMemorySize, d.CommandMemoryMax)
	}
	return n << shift, nil
}

// offValue is the setting that turns a command limit off.
const offValue = "off"

// autoValue is the value of settings that pick for themselves.
const autoValue = "auto"

// MinCommandTasks is the smallest task limit that device.command-tasks-max
// accepts. Below it a shell could not run a pipeline.
const MinCommandTasks = 64

// CommandTasks parses device.command-tasks-max. It returns 0 for no limit
// set by talaria (off or 0), and otherwise the limit.
func (d Device) CommandTasks() (int64, error) {
	v := strings.TrimSpace(strings.ToLower(d.CommandTasksMax))
	switch v {
	case offValue, "0":
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < MinCommandTasks {
		return 0, fmt.Errorf("%w: %q", ErrTasksMax, d.CommandTasksMax)
	}
	return n, nil
}
