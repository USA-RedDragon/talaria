// Package broker is the daemon side of browser control. It listens on a
// private Unix socket for the native messaging host that Firefox starts for
// the Talaria extension, and sends the extension requests (docs/browser.md).
package broker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/nativemsg"
)

// SocketName is the socket's file name in the state directory.
const SocketName = "browser.sock"

// SocketEnv overrides the socket path for the native host.
const SocketEnv = "TALARIA_BROWSER_SOCKET"

// DiagnosticChromiumID belongs only to the unpacked test extension.
const DiagnosticChromiumID = "ehdkilnabplbcibeojaohdgaohanpgdf"

// maxSocketPath is the longest Unix socket path Linux and macOS accept.
const maxSocketPath = 103

// Message types between the broker and the extension.
const (
	TypeHostHello = "host_hello"
	TypeHello     = "hello"
	TypeRequest   = "request"
	TypeResponse  = "response"
	TypeEvent     = "event"
	TypeConfig    = "config"
	// TypeUpdateStatus is the extension telling the daemon how its own
	// update stands (Message.Update).
	TypeUpdateStatus = "update_status"
	// TypeReplaced tells an extension that a newer connection took its
	// place, so it must not reconnect on its own.
	TypeReplaced = "replaced"
	// TypeDNSResolve is a managed extension asking the daemon to resolve a
	// host name; TypeDNSResult is the answer.
	TypeDNSResolve = "dns_resolve"
	TypeDNSResult  = "dns_result"
	// TypePasskeyRequest, TypePasskeyUse and TypePasskeyVault are the
	// extension asking the daemon before a passkey ceremony, reporting its
	// outcome and reading or writing the encrypted passkey vault on the
	// hub; TypePasskeyResult is the answer to each.
	TypePasskeyRequest = "passkey_request"
	TypePasskeyUse     = "passkey_use"
	TypePasskeyVault   = "passkey_vault"
	TypePasskeyResult  = "passkey_result"
)

// Kinds of passkey calls the daemon hands its passkey handler.
const (
	KindPasskeyRequest = "request"
	KindPasskeyUse     = "use"
)

// MaxPasskeyConcurrent is how many passkey calls one connection may have
// running.
const MaxPasskeyConcurrent = 4

// CodeRefused is the code of an answer the extension refused on purpose.
const CodeRefused = "refused"

// Codes of a failed dns_result.
const (
	CodeBadRequest   = "bad_request"
	CodeBusy         = "busy"
	CodeDNSTimeout   = "timeout"
	CodeLookupFailed = "lookup_failed"
	CodeDNSDisabled  = "disabled"
)

// DNS reverse RPC bounds.
const (
	// MaxDNSConcurrent is how many lookups one connection may have running.
	MaxDNSConcurrent = 4
	// MaxDNSDeadline caps the request's own deadline_ms.
	MaxDNSDeadline = 5 * time.Second
	// MaxDNSAnswers is the most addresses one answer carries; more fails.
	MaxDNSAnswers = 32
)

// Errors from Call.
var (
	ErrNotConnected = errors.New("the Talaria Firefox extension is not connected")
	ErrClosed       = errors.New("the Talaria Firefox extension disconnected")
)

// Message is every frame on the socket. Unused fields are empty.
type Message struct {
	Type       string          `json:"type"`
	ID         string          `json:"id,omitempty"`
	Op         string          `json:"op,omitempty"`
	Args       json.RawMessage `json:"args,omitempty"`
	OK         bool            `json:"ok,omitempty"`
	Result     json.RawMessage `json:"result,omitempty"`
	Error      string          `json:"error,omitempty"`
	Code       string          `json:"code,omitempty"`
	AllowHosts []string        `json:"allow_hosts,omitempty"`
	// ConfirmHosts are sites, besides Salesforce, where every click needs
	// the user's approval (docs/browser.md section 7.1).
	ConfirmHosts []string `json:"confirm_hosts,omitempty"`
	// AutologinHosts are exact hosts where browser_login may submit the
	// login form Firefox filled (docs/browser.md section 7.4).
	AutologinHosts []string `json:"autologin_hosts,omitempty"`
	// AutologinMethods maps an autologin host to the visible text of the
	// sign-in method button browser_login clicks when the page shows a
	// method picker instead of a password form (section 7.4).
	AutologinMethods map[string]string `json:"autologin_methods,omitempty"`
	ExtensionID      string            `json:"extension_id,omitempty"`
	Engine           string            `json:"engine,omitempty"`
	InstallationID   string            `json:"installation_id,omitempty"`
	HostPID          int               `json:"host_pid,omitempty"`
	Version          string            `json:"version,omitempty"`
	Browser          string            `json:"browser,omitempty"`
	// Build is the digest of the extension's files (extension
	// Build), in the hello. Empty from an extension older than 0.32.11.
	Build string `json:"build,omitempty"`
	// Features are the named capabilities the extension has (extension
	// background.js FEATURES). Empty from an extension older than 0.32.22,
	// which the plugin maps by its version.
	Features []string `json:"features,omitempty"`
	// InstallType is management.getSelf().installType in the hello:
	// "normal" for an installed release, "development" for an unpacked or
	// temporary add-on. Empty from an extension older than 0.32.66.
	InstallType string `json:"install_type,omitempty"`
	// Standby in the hello: the extension lost its place to another one
	// and retries on its own; it connects only while nobody else is.
	Standby bool `json:"standby,omitempty"`
	// DaemonVersion and PluginVersion are in the config message: the
	// release versions of the daemon and of the plugin it talks to. An
	// extension older than either asks Firefox for an update.
	DaemonVersion string `json:"daemon_version,omitempty"`
	PluginVersion string `json:"plugin_version,omitempty"`
	// Update is the extension's own update state: "checking", "current",
	// "pending" (an update waits for no action to be in flight),
	// "throttled", "error" or "manual" (Firefox cannot be asked for a
	// check). UpdateVersion is the version that waits.
	Update        string `json:"update,omitempty"`
	UpdateVersion string `json:"update_version,omitempty"`
	// HubURL is the daemon's hub.url. The extension keeps agent tabs off
	// the hub.
	HubURL string `json:"hub_url,omitempty"`
	// DeviceID is the id the hub gave this device, once the exec leg
	// connected. The page chat names it so the hub uses this computer's
	// Firefox for the chat.
	DeviceID string `json:"device_id,omitempty"`
	// State is only in the legacyAuth message.
	State string `json:"state,omitempty"`
	// Host, DeadlineMS and Addrs are the dns_resolve request (host and
	// the request's own deadline in milliseconds) and the dns_result
	// answer (every address).
	Host       string   `json:"host,omitempty"`
	DeadlineMS int      `json:"deadline_ms,omitempty"`
	Addrs      []string `json:"addrs,omitempty"`
	// PasskeySites are the sites that have a passkey grant, pushed in the
	// config message: the exact rp_id and origin pairs the extension may
	// answer ceremonies for.
	PasskeySites []PasskeySite `json:"passkey_sites,omitempty"`
	// PasskeyLoopback says the daemon was built to allow loopback origins
	// (a test against a local relying party). Never true in production.
	PasskeyLoopback bool `json:"passkey_loopback,omitempty"`
}

// PasskeySite is one site the extension may answer passkey ceremonies on.
type PasskeySite struct {
	RpID   string `json:"rp_id"`
	Origin string `json:"origin"`
}

// PasskeyHandler answers the extension's passkey_request and passkey_use
// calls. kind is one of the KindPasskey constants.
type PasskeyHandler func(ctx context.Context, kind string, args json.RawMessage) (any, error)

type passkeyPeerKey struct{}

func PasskeyPeerFromContext(ctx context.Context) uint64 {
	peer, _ := ctx.Value(passkeyPeerKey{}).(uint64)
	return peer
}

// VaultHandler answers the extension's passkey_vault calls. The blob is
// end-to-end encrypted; the daemon never sees plaintext.
type VaultHandler func(ctx context.Context, args json.RawMessage) (any, error)

// legacyAuth lets an extension from releases 0.7.0 to 0.15.0, which ran
// requests only after the daemon reported a hub sign-in, keep working
// until Firefox updates it. Later extensions ignore it.
var legacyAuth = Message{Type: "auth_status", State: "signed_in"} //nolint:gochecknoglobals // fixed message

// Hello describes the connected extension.
type Hello struct {
	Engine         string
	InstallationID string
	ExtensionID    string
	Version        string
	Browser        string
	HostPID        int
	// Update and UpdateVersion are the extension's own update state, as in
	// Message. Empty from an extension that does not report it.
	Update        string
	UpdateVersion string
	Build         string
	Features      []string
	// Dev is a development build: loaded unpacked or as a temporary
	// add-on (install type "development"), or without the build digest
	// every release carries. It never takes the place of an installed
	// extension.
	Dev bool
}

// Options configure a Broker.
type Options struct {
	// Path of the socket. Its directory is created with mode 0700.
	Path string
	// ExtensionID is the only extension id the broker accepts.
	ExtensionID string
	// AllowHosts are loopback or private network host names the extension
	// may open in agent tabs. All others are blocked there.
	AllowHosts []string
	// ConfirmHosts are host names (with their subdomains) where every
	// click and every Enter or Space key press needs the user's approval
	// (once, for the chat or always), and scripts may only read, as on
	// Salesforce.
	ConfirmHosts []string
	// AutologinHosts are exact host names where browser_login may submit
	// the login form that Firefox filled from its saved logins.
	AutologinHosts []string
	// AutologinMethods maps an autologin host to the label of the method
	// button the extension clicks on a sign-in method picker.
	AutologinMethods map[string]string
	// DaemonVersion is the daemon's release version, sent to the extension
	// so it can update itself when it is older. A dev build is no version
	// and asks for nothing.
	DaemonVersion string
	// HelloTimeout bounds the handshake. Defaults to 10 seconds.
	HelloTimeout time.Duration
	// HubURL is the daemon's hub.url, which agent tabs may not open.
	HubURL string
	// Lookup resolves a host name for a managed Chromium extension (the
	// dns_resolve reverse RPC). It is the CI-only switch for managed
	// Chromium IDs: Listen refuses a Chromium-format ExtensionID without
	// it, and refuses it for a Firefox ID.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
}

// chromiumID is the format of a Chromium extension id.
var chromiumID = regexp.MustCompile(`^[a-p]{32}$`)

// requestID bounds a dns_resolve id.
var requestID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// dnsLabel is a lowercase ASCII (punycode) host name label.
var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func (o Options) managed() bool {
	return chromiumID.MatchString(o.ExtensionID) && o.ExtensionID != DiagnosticChromiumID
}

// Error is an operation the extension answered with ok false.
type Error struct {
	Op      string
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Op + ": " + e.Message }

// Refused reports whether the extension refused the operation, as opposed
// to trying it and failing.
func (e *Error) Refused() bool { return e.Code == CodeRefused }

// Broker serves one extension connection at a time. A newer one replaces
// the older, except that a development build never replaces an installed
// extension and a standby hello never replaces anyone (yields).
type Broker struct {
	opts Options
	ln   *net.UnixListener

	mu       sync.Mutex
	cur      *conn
	changed  chan struct{}
	closed   bool
	chromium *Broker
	// dnsSlots bounds lookups still running, across connections.
	dnsSlots chan struct{}
	// Pin the diagnostic endpoint to its first installation across reconnects.
	installation string
	deviceID     string
	// pluginVersion is the plugin's version, from its welcome.
	pluginVersion string
	passkeyPeer   uint64
	// passkey answers the extension's passkey_request and passkey_use
	// calls (the grant gate); nil until SetPasskeyHandler.
	passkey PasskeyHandler
	// vault answers the extension's passkey_vault calls; nil until
	// SetVaultHandler.
	vault VaultHandler
	// passkeySlots bounds passkey calls still running, across connections.
	passkeySlots chan struct{}
	// passkeySites and passkeyLoopback are the config push state.
	passkeySites    []PasskeySite
	passkeyLoopback bool
}

type conn struct {
	c           net.Conn
	hello       Hello
	writeMu     sync.Mutex
	mu          sync.Mutex
	pending     map[string]chan Message
	done        chan struct{}
	passkeyPeer uint64
	// dns holds the in-flight lookup ids, at most MaxDNSConcurrent.
	dns map[string]struct{}
}

// Listen creates the socket. A stale socket file at Path is removed.
func Listen(opts Options) (*Broker, error) {
	if opts.Path == "" || opts.ExtensionID == "" {
		return nil, errors.New("broker: Path and ExtensionID are required")
	}
	if opts.ExtensionID == DiagnosticChromiumID {
		return nil, errors.New("broker: the diagnostic extension cannot be the default")
	}
	if opts.managed() != (opts.Lookup != nil) {
		return nil, errors.New("broker: Lookup is only for a managed Chromium ExtensionID, and that needs Lookup")
	}
	if len(opts.Path) > maxSocketPath {
		return nil, fmt.Errorf("broker: socket path %s is longer than %d bytes", opts.Path, maxSocketPath)
	}
	if opts.HelloTimeout <= 0 {
		opts.HelloTimeout = 10 * time.Second
	}
	if err := os.MkdirAll(filepath.Dir(opts.Path), 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(filepath.Dir(opts.Path), 0o700); err != nil {
		return nil, err
	}
	if err := os.Remove(opts.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: opts.Path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(opts.Path, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return &Broker{opts: opts, ln: ln, changed: make(chan struct{}), dnsSlots: make(chan struct{}, MaxDNSConcurrent),
		passkeySlots: make(chan struct{}, MaxPasskeyConcurrent)}, nil
}

// ForChromium opts a test listener into the unpacked diagnostic extension.
// Call it before launching Chromium. Only the socket is shared; the default
// endpoint's settings, grants and calls stay on Firefox.
func (b *Broker) ForChromium() *Broker {
	if b.ln == nil {
		return b
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.chromium == nil {
		b.chromium = &Broker{opts: Options{ExtensionID: DiagnosticChromiumID}, changed: make(chan struct{}), closed: b.closed}
	}
	return b.chromium
}

// Serve accepts host connections until ctx ends.
func (b *Broker) Serve(ctx context.Context) error {
	if b.ln == nil {
		return errors.New("broker: serve the parent listener instead")
	}
	defer func() {
		b.drop(nil)
		b.mu.Lock()
		diagnostic := b.chromium
		b.mu.Unlock()
		if diagnostic != nil {
			diagnostic.drop(nil)
		}
	}()
	go func() {
		<-ctx.Done()
		_ = b.ln.Close()
	}()
	for {
		c, err := b.ln.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				return nil //nolint:nilerr // shutdown is not an error
			}
			return err
		}
		if err := checkPeer(c); err != nil {
			slog.Warn("Refusing browser host connection", "error", err)
			_ = c.Close()
			continue
		}
		go b.handshake(ctx, c)
	}
}

// Older extensions can report updates before their async hello finishes.
// Discard known extension frames under the original handshake deadline:
// hello carries the latest status, and there are no pending calls yet.
func readExtensionHello(c net.Conn) (Message, bool) {
	for {
		var m Message
		if err := readMsg(c, &m); err != nil {
			slog.Warn("Browser extension sent no hello", "error", err)
			return Message{}, false
		}
		switch m.Type {
		case TypeHello:
			return m, true
		case TypeUpdateStatus, TypeEvent, TypeResponse:
			continue
		default:
			slog.Warn("Unexpected browser extension message before hello", "type", m.Type)
			return Message{}, false
		}
	}
}

func (b *Broker) handshake(ctx context.Context, c net.Conn) {
	_ = c.SetReadDeadline(time.Now().Add(b.opts.HelloTimeout))
	var hh Message
	if err := readMsg(c, &hh); err != nil || hh.Type != TypeHostHello {
		slog.Warn("Browser host sent no host_hello", "error", err)
		_ = c.Close()
		return
	}
	if hh.ExtensionID == DiagnosticChromiumID {
		b.mu.Lock()
		diagnostic := b.chromium
		b.mu.Unlock()
		if diagnostic != nil {
			diagnostic.connect(ctx, c, hh)
			return
		}
	}
	if hh.ExtensionID != b.opts.ExtensionID {
		slog.Warn("Refusing browser host for another extension", "extension_id", hh.ExtensionID)
		_ = c.Close()
		return
	}
	b.connect(ctx, c, hh)
}

// crypto.randomUUID() returns canonical lowercase UUIDv4. It identifies
// an installation, not permission to connect.
var installationID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func (b *Broker) validHello(m Message) bool {
	if m.ExtensionID != "" && m.ExtensionID != b.opts.ExtensionID {
		return false
	}
	if b.opts.managed() {
		return m.Engine == "chromium" && installationID.MatchString(m.InstallationID)
	}
	if b.opts.ExtensionID != DiagnosticChromiumID {
		return m.Engine == "" || m.Engine == "firefox"
	}
	return m.Engine == "chromium" && installationID.MatchString(m.InstallationID) &&
		len(m.Features) == 2 && slices.Contains(m.Features, "fixture_snapshot") && slices.Contains(m.Features, "no_webRequestBlocking")
}

func (b *Broker) connect(ctx context.Context, c net.Conn, hh Message) {
	eh, ok := readExtensionHello(c)
	if !ok || !b.validHello(eh) {
		_ = c.Close()
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	cn := &conn{
		c: c,
		hello: Hello{ExtensionID: hh.ExtensionID, Version: eh.Version, Browser: eh.Browser, HostPID: hh.HostPID,
			Update: eh.Update, UpdateVersion: eh.UpdateVersion, Build: eh.Build, Features: eh.Features},
		pending: map[string]chan Message{},
		done:    make(chan struct{}),
		dns:     map[string]struct{}{},
	}
	if hh.ExtensionID == DiagnosticChromiumID || b.opts.managed() {
		cn.hello.Engine, cn.hello.InstallationID = eh.Engine, eh.InstallationID
	} else {
		cn.hello.Dev = devBuild(eh)
	}
	b.mu.Lock()
	if b.closed || (b.installation != "" && b.installation != cn.hello.InstallationID) {
		b.mu.Unlock()
		_ = c.Close()
		return
	}
	if yields(b.cur, cn.hello, eh.Standby) {
		b.mu.Unlock()
		// replaced makes the extension stand by instead of retrying at once.
		_ = cn.write(Message{Type: TypeReplaced})
		_ = c.Close()
		slog.Debug("Browser extension standing by", "version", eh.Version, "dev", cn.hello.Dev, "host_pid", hh.HostPID)
		return
	}
	if err := cn.write(b.configLocked()); err != nil {
		b.mu.Unlock()
		slog.Warn("Could not configure the browser extension", "error", err)
		_ = c.Close()
		return
	}
	if hh.ExtensionID != DiagnosticChromiumID && !b.opts.managed() {
		_ = cn.write(legacyAuth)
	}
	b.installation = cn.hello.InstallationID
	old := b.cur
	b.passkeyPeer++
	cn.passkeyPeer = b.passkeyPeer
	b.cur = cn
	b.notifyLocked()
	b.mu.Unlock()
	if old != nil {
		_ = old.write(Message{Type: TypeReplaced})
		old.close()
	}
	slog.Info("Browser extension connected", "version", eh.Version, "browser", eh.Browser, "host_pid", hh.HostPID,
		"dev", cn.hello.Dev)
	b.readLoop(ctx, cn)
	b.drop(cn)
}

// devBuild reports a Firefox hello from a development build: one Firefox
// loaded unpacked or as a temporary add-on, or one without the build
// digest that every release since 0.32.11 carries (a test harness loading
// extension/core from an older checkout).
func devBuild(m Message) bool {
	return m.InstallType == "development" || m.Build == ""
}

// yields reports whether a new connection must leave cur in place: a
// development build never displaces an installed extension, and a standby
// hello displaces only a development build. Call with mu held.
func yields(cur *conn, next Hello, standby bool) bool {
	if cur == nil {
		return false
	}
	if next.Dev && !cur.hello.Dev {
		return true
	}
	return standby && (next.Dev || !cur.hello.Dev)
}

func (b *Broker) drop(cn *conn) {
	b.mu.Lock()
	if cn == nil {
		b.closed = true
		cn = b.cur
	}
	if b.cur == cn && cn != nil {
		b.cur = nil
		b.notifyLocked()
	}
	b.mu.Unlock()
	if cn != nil {
		cn.close()
	}
}

func (b *Broker) configLocked() Message {
	return Message{Type: TypeConfig, AllowHosts: b.opts.AllowHosts, ConfirmHosts: b.opts.ConfirmHosts,
		AutologinHosts: b.opts.AutologinHosts, AutologinMethods: b.opts.AutologinMethods, HubURL: b.opts.HubURL, DeviceID: b.deviceID,
		DaemonVersion: b.opts.DaemonVersion, PluginVersion: b.pluginVersion,
		PasskeySites: b.passkeySites, PasskeyLoopback: b.passkeyLoopback}
}

// SetPluginVersion records the plugin's version and sends the config again
// to the connected extension when it changed.
func (b *Broker) SetPluginVersion(v string) {
	b.mu.Lock()
	if b.pluginVersion == v {
		b.mu.Unlock()
		return
	}
	b.pluginVersion = v
	cn, m := b.cur, b.configLocked()
	b.mu.Unlock()
	if cn != nil {
		if err := cn.write(m); err != nil {
			slog.Warn("Could not configure the browser extension", "error", err)
		}
	}
}

// SetDeviceID records the id the hub gave this device and sends the config
// again to the connected extension when it changed.
func (b *Broker) SetDeviceID(id string) {
	b.mu.Lock()
	if b.deviceID == id {
		b.mu.Unlock()
		return
	}
	b.deviceID = id
	cn, m := b.cur, b.configLocked()
	b.mu.Unlock()
	if cn != nil {
		if err := cn.write(m); err != nil {
			slog.Warn("Could not configure the browser extension", "error", err)
		}
	}
}

// SetAutologin replaces the autologin hosts and the per-host sign-in
// methods, and sends the config again to the connected extension when they
// changed. The daemon calls it when a sign-in grant is added, used up,
// expires or is revoked.
func (b *Broker) SetAutologin(hosts []string, methods map[string]string) {
	b.mu.Lock()
	if slices.Equal(b.opts.AutologinHosts, hosts) && maps.Equal(b.opts.AutologinMethods, methods) {
		b.mu.Unlock()
		return
	}
	b.opts.AutologinHosts, b.opts.AutologinMethods = slices.Clone(hosts), maps.Clone(methods)
	cn, m := b.cur, b.configLocked()
	b.mu.Unlock()
	if cn != nil {
		if err := cn.write(m); err != nil {
			slog.Warn("Could not configure the browser extension", "error", err)
		}
	}
}

// SetPasskeyHandler registers the answer to the extension's passkey_request
// and passkey_use calls: the grant gate in front of this broker.
func (b *Broker) SetPasskeyHandler(h PasskeyHandler) {
	b.mu.Lock()
	b.passkey = h
	b.mu.Unlock()
}

// SetVaultHandler registers the answer to the extension's passkey_vault
// calls: the proxy to the hub's vault API.
func (b *Broker) SetVaultHandler(h VaultHandler) {
	b.mu.Lock()
	b.vault = h
	b.mu.Unlock()
}

func (b *Broker) PasskeyPeer() uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cur == nil {
		return 0
	}
	return b.cur.passkeyPeer
}

// SetPasskeySites replaces the sites that have a passkey grant and sends the
// config again to the connected extension when they changed.
func (b *Broker) SetPasskeySites(sites []PasskeySite) {
	b.mu.Lock()
	if slices.Equal(b.passkeySites, sites) {
		b.mu.Unlock()
		return
	}
	b.passkeySites = slices.Clone(sites)
	cn, m := b.cur, b.configLocked()
	b.mu.Unlock()
	if cn != nil {
		if err := cn.write(m); err != nil {
			slog.Warn("Could not configure the browser extension", "error", err)
		}
	}
}

// SetPasskeyLoopback records whether the daemon was built to allow loopback
// origins (a test) and sends the config again when it changed.
func (b *Broker) SetPasskeyLoopback(on bool) {
	b.mu.Lock()
	if b.passkeyLoopback == on {
		b.mu.Unlock()
		return
	}
	b.passkeyLoopback = on
	cn, m := b.cur, b.configLocked()
	b.mu.Unlock()
	if cn != nil {
		if err := cn.write(m); err != nil {
			slog.Warn("Could not configure the browser extension", "error", err)
		}
	}
}

// notifyLocked wakes everyone waiting on Changed. Call with mu held.
func (b *Broker) notifyLocked() {
	close(b.changed)
	b.changed = make(chan struct{})
}

// Changed returns a channel that is closed the next time an extension
// connects or goes away.
func (b *Broker) Changed() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.changed
}

// Connected returns the current extension, if any.
func (b *Broker) Connected() (Hello, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cur == nil {
		return Hello{}, false
	}
	return b.cur.hello, true
}

// WaitConnected blocks until an extension is connected or ctx ends.
func (b *Broker) WaitConnected(ctx context.Context) (Hello, error) {
	for {
		b.mu.Lock()
		cur, ch := b.cur, b.changed
		b.mu.Unlock()
		if cur != nil {
			return cur.hello, nil
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return Hello{}, ctx.Err()
		}
	}
}

// Call sends op with args to the extension and waits for its answer.
func (b *Broker) Call(ctx context.Context, op string, args any) (json.RawMessage, error) {
	b.mu.Lock()
	cn := b.cur
	b.mu.Unlock()
	if cn == nil {
		return nil, ErrNotConnected
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	id := newID()
	ch := make(chan Message, 1)
	cn.mu.Lock()
	cn.pending[id] = ch
	cn.mu.Unlock()
	defer func() {
		cn.mu.Lock()
		delete(cn.pending, id)
		cn.mu.Unlock()
	}()
	if err := cn.write(Message{Type: TypeRequest, ID: id, Op: op, Args: raw}); err != nil {
		cn.close()
		return nil, fmt.Errorf("%w: %w", ErrClosed, err)
	}
	select {
	case m := <-ch:
		if !m.OK {
			return nil, &Error{Op: op, Code: m.Code, Message: m.Error}
		}
		return m.Result, nil
	case <-cn.done:
		return nil, ErrClosed
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (cn *conn) write(m Message) error {
	data, err := json.Marshal(m)
	if err != nil {
		return err
	}
	cn.writeMu.Lock()
	defer cn.writeMu.Unlock()
	_ = cn.c.SetWriteDeadline(time.Now().Add(30 * time.Second))
	return nativemsg.Write(cn.c, data, nativemsg.MaxToBrowser)
}

func (b *Broker) readLoop(ctx context.Context, cn *conn) {
	for {
		var m Message
		if err := readMsg(cn.c, &m); err != nil {
			slog.Info("Browser extension disconnected", "error", err)
			return
		}
		switch m.Type {
		case TypeResponse:
			cn.mu.Lock()
			ch := cn.pending[m.ID]
			cn.mu.Unlock()
			if ch != nil {
				select {
				case ch <- m:
				default:
				}
			}
		case TypeDNSResolve:
			b.startDNS(ctx, cn, m)
		case TypePasskeyRequest:
			b.startPasskey(ctx, cn, m, KindPasskeyRequest)
		case TypePasskeyUse:
			b.startPasskey(ctx, cn, m, KindPasskeyUse)
		case TypePasskeyVault:
			b.startPasskey(ctx, cn, m, "")
		case TypeUpdateStatus:
			b.mu.Lock()
			cn.hello.Update, cn.hello.UpdateVersion = m.Update, m.UpdateVersion
			if b.cur == cn {
				b.notifyLocked()
			}
			b.mu.Unlock()
			slog.Info("Browser extension update", "state", m.Update, "version", m.UpdateVersion)
		case TypeEvent:
			logBrowserEvent(m)
		default:
			slog.Debug("Ignoring browser message", "type", m.Type)
		}
	}
}

// Never log raw extension args: even an unexpected reason must not put
// URLs or page data in the journal.
func logBrowserEvent(m Message) {
	switch m.Op {
	case "agent_tab_closing", "agent_tab_closed", "window_closed":
	default:
		return
	}
	var e struct {
		Tab, Win, Before, After int
		Reason                  string
	}
	if json.Unmarshal(m.Args, &e) != nil {
		return
	}
	switch e.Reason {
	case "turn ended", "chat idle", "kept tab, chat idle", "chat deleted or subagent ended",
		"tab_close", "failed open", "login restore", "user, page or Firefox":
	default:
		e.Reason = "unknown"
	}
	slog.Info("Browser lifecycle", "event", m.Op, "tab", e.Tab, "window", e.Win, "reason", e.Reason,
		"windows_before", e.Before, "windows_after", e.After)
}

func (cn *conn) close() {
	cn.mu.Lock()
	defer cn.mu.Unlock()
	select {
	case <-cn.done:
	default:
		close(cn.done)
		_ = cn.c.Close()
	}
}

func readMsg(c net.Conn, m *Message) error {
	data, err := nativemsg.Read(c, nativemsg.MaxFromBrowser)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, m)
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// dnsFail answers a dns_resolve without addresses.
func dnsFail(cn *conn, id, code, msg string) {
	_ = cn.write(Message{Type: TypeDNSResult, ID: id, Code: code, Error: msg})
}

// startDNS serves one dns_resolve from cn, never blocking the read loop.
// It fails closed: any problem is an answer with no addresses. The answer
// goes only to the connection that asked. A slot, shared by every
// connection, is held until Lookup itself returns, so a Lookup that ignores
// its context cannot make goroutines pile up: further requests get busy.
func (b *Broker) startDNS(parent context.Context, cn *conn, m Message) {
	if b.opts.Lookup == nil {
		dnsFail(cn, "", CodeDNSDisabled, "dns_resolve is not enabled")
		return
	}
	if !requestID.MatchString(m.ID) {
		dnsFail(cn, "", CodeBadRequest, "bad request id")
		return
	}
	if !validDNSHost(m.Host) || m.DeadlineMS < 1 || m.DeadlineMS > int(MaxDNSDeadline/time.Millisecond) {
		dnsFail(cn, m.ID, CodeBadRequest, "bad host or deadline")
		return
	}
	cn.mu.Lock()
	_, dup := cn.dns[m.ID]
	if !dup {
		cn.dns[m.ID] = struct{}{}
	}
	cn.mu.Unlock()
	if dup {
		dnsFail(cn, m.ID, CodeBadRequest, "duplicate request id")
		return
	}
	release := func() {
		cn.mu.Lock()
		delete(cn.dns, m.ID)
		cn.mu.Unlock()
	}
	select {
	case b.dnsSlots <- struct{}{}:
	default:
		release()
		dnsFail(cn, m.ID, CodeBusy, "too many lookups in flight")
		return
	}
	ctx, cancel := context.WithTimeout(parent, time.Duration(m.DeadlineMS)*time.Millisecond)
	type result struct {
		addrs []netip.Addr
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		a, err := b.opts.Lookup(ctx, m.Host)
		<-b.dnsSlots
		ch <- result{a, err}
	}()
	go func() {
		defer cancel()
		fail := func(code, msg string) Message {
			return Message{Type: TypeDNSResult, ID: m.ID, Code: code, Error: msg}
		}
		var out Message
		select {
		case <-cn.done:
			release()
			return
		case <-ctx.Done():
			out = fail(CodeDNSTimeout, "lookup timed out")
		case r := <-ch:
			out = answer(m.ID, r.addrs, r.err, fail)
		}
		// The peer can reuse an ID as soon as it reads this reply.
		release()
		_ = cn.write(out)
	}()
}

func answer(id string, addrs []netip.Addr, err error, fail func(code, msg string) Message) Message {
	if err != nil || len(addrs) == 0 || len(addrs) > MaxDNSAnswers {
		return fail(CodeLookupFailed, "lookup failed")
	}
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		if !a.IsValid() {
			return fail(CodeLookupFailed, "lookup failed")
		}
		out = append(out, a.Unmap().String())
	}
	return Message{Type: TypeDNSResult, ID: id, OK: true, Addrs: out}
}

// validDNSHost accepts only lowercase ASCII names, not IP literals.
func validDNSHost(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return false
	}
	for _, l := range strings.Split(h, ".") {
		if !dnsLabel.MatchString(l) {
			return false
		}
	}
	return true
}

// passkeyFail answers a passkey call without a result.
func passkeyFail(cn *conn, id, code, msg string) {
	_ = cn.write(Message{Type: TypePasskeyResult, ID: id, Code: code, Error: msg})
}

// startPasskey serves one passkey_request, passkey_use or passkey_vault from
// cn, never blocking the read loop. A kind of "" means a vault call. The
// answer goes only to the connection that asked.
func (b *Broker) startPasskey(parent context.Context, cn *conn, m Message, kind string) {
	if !requestID.MatchString(m.ID) {
		passkeyFail(cn, "", CodeBadRequest, "bad request id")
		return
	}
	b.mu.Lock()
	handler, vault := b.passkey, b.vault
	active := b.cur == cn
	b.mu.Unlock()
	switch {
	case !active:
		passkeyFail(cn, m.ID, CodeRefused, "browser connection was replaced")
		return
	case kind != "" && handler == nil:
		passkeyFail(cn, m.ID, CodeRefused, "passkeys are not enabled on this daemon")
		return
	case kind == "" && vault == nil:
		passkeyFail(cn, m.ID, CodeRefused, "passkey sync is not enabled on this daemon")
		return
	}
	cn.mu.Lock()
	_, dup := cn.dns[m.ID]
	if !dup {
		cn.dns[m.ID] = struct{}{}
	}
	cn.mu.Unlock()
	if dup {
		passkeyFail(cn, m.ID, CodeBadRequest, "duplicate request id")
		return
	}
	release := func() {
		cn.mu.Lock()
		delete(cn.dns, m.ID)
		cn.mu.Unlock()
	}
	select {
	case b.passkeySlots <- struct{}{}:
	default:
		release()
		passkeyFail(cn, m.ID, CodeBusy, "too many passkey calls in flight")
		return
	}
	go func() {
		defer release()
		defer func() { <-b.passkeySlots }()
		ctx, cancel := context.WithTimeout(parent, 30*time.Second)
		defer cancel()
		var (
			res any
			err error
		)
		if kind == "" {
			res, err = vault(ctx, m.Args)
		} else {
			res, err = handler(context.WithValue(ctx, passkeyPeerKey{}, cn.passkeyPeer), kind, m.Args)
		}
		out := Message{Type: TypePasskeyResult, ID: m.ID}
		var berr *Error
		switch {
		case err == nil:
			out.OK = true
			if res != nil {
				raw, merr := json.Marshal(res)
				if merr != nil {
					out.OK = false
					out.Code, out.Error = "error", "the passkey answer could not be encoded"
				} else {
					out.Result = raw
				}
			}
		case errors.As(err, &berr):
			out.Code, out.Error = berr.Code, berr.Message
		default:
			out.Code, out.Error = "error", "the passkey call failed"
			slog.Warn("Passkey call failed", "kind", kind, "error", err)
		}
		_ = cn.write(out)
	}()
}
