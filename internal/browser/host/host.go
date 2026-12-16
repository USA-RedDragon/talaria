// Package host is the native messaging host that Firefox starts for the
// Talaria extension. It dials the run daemon's browser socket and relays
// frames between it and Firefox, unchanged except for size limits.
package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/nativemsg"
)

// Name is the native messaging host name the extension connects to.
const Name = "talaria"

// LegacyName is the host name of extension versions before the rename to
// talaria. Migrate keeps its manifest, pointed at the talaria binary, so
// that such a version still connects until Firefox updates it.
const LegacyName = "hermes_device"

// ExtensionID is the id of the Talaria Firefox extension.
const ExtensionID = "browser@hermes-device"

// SocketFileName is the file next to the manifest that holds the daemon's
// socket path, so the host finds a socket outside the default state
// directory without help from Firefox's environment.
const SocketFileName = Name + ".socket"

const dialTimeout = 5 * time.Second

// ErrWrongExtension is returned when Firefox starts the host for another
// extension.
var ErrWrongExtension = errors.New("native host started for an unknown extension")

// ciManaged reports whether id is the CI-only managed Chromium id the
// binary was built with (main's link-time variable, empty in releases).
func ciManaged(id, built string) bool {
	return built != "" && len(id) == 32 && id == built && id != broker.DiagnosticChromiumID &&
		strings.Trim(id, "abcdefghijklmnop") == ""
}

// Invocation recognizes Firefox's manifest path and extension id, or the
// diagnostic Chromium origin with an explicit socket (no manifest path).
func Invocation(args []string) (manifest, extensionID string, ok bool) {
	return InvocationFor(args, "")
}

// InvocationFor is Invocation that also accepts the origin of the managed
// Chromium id the binary was built with for CI (empty: none).
func InvocationFor(args []string, built string) (manifest, extensionID string, ok bool) {
	if len(args) == 2 && args[1] == "chrome-extension://"+broker.DiagnosticChromiumID+"/" && filepath.IsAbs(os.Getenv(broker.SocketEnv)) {
		return "", broker.DiagnosticChromiumID, true
	}
	if len(args) == 2 && ciManaged(built, built) && args[1] == "chrome-extension://"+built+"/" &&
		filepath.IsAbs(os.Getenv(broker.SocketEnv)) {
		return "", built, true
	}
	if len(args) != 3 || args[2] == built || args[2] == broker.DiagnosticChromiumID || !strings.HasSuffix(args[1], ".json") || !filepath.IsAbs(args[1]) {
		return "", "", false
	}
	return args[1], args[2], true
}

// Run relays until either side closes. The diagnostic host must never
// use the manifest lookup or daemon default in place of its test socket.
func Run(in io.Reader, out io.Writer, sock, extensionID string) error {
	return RunFor(in, out, sock, extensionID, "")
}

// RunFor is Run that also serves the managed Chromium id the binary was
// built with for CI (empty: none).
func RunFor(in io.Reader, out io.Writer, sock, extensionID, built string) error {
	diagnostic := extensionID == broker.DiagnosticChromiumID && filepath.IsAbs(sock) && sock == os.Getenv(broker.SocketEnv)
	managed := ciManaged(extensionID, built) && filepath.IsAbs(sock) && sock == os.Getenv(broker.SocketEnv)
	if extensionID != ExtensionID && !diagnostic && !managed {
		return fmt.Errorf("%w: %q", ErrWrongExtension, extensionID)
	}
	dctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()
	var d net.Dialer
	c, err := d.DialContext(dctx, "unix", sock)
	if err != nil {
		return fmt.Errorf("the talaria daemon is not running (dial %s): %w", sock, err)
	}
	defer c.Close()
	hello, err := json.Marshal(broker.Message{Type: broker.TypeHostHello, ExtensionID: extensionID, HostPID: os.Getpid()})
	if err != nil {
		return err
	}
	if err := nativemsg.Write(c, hello, nativemsg.MaxToBrowser); err != nil {
		return err
	}
	errc := make(chan error, 2)
	go func() { errc <- pump(in, c, nativemsg.MaxFromBrowser, nativemsg.MaxFromBrowser) }()
	go func() { errc <- pump(c, out, nativemsg.MaxToBrowser, nativemsg.MaxToBrowser) }()
	err = <-errc
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func pump(r io.Reader, w io.Writer, readLimit, writeLimit int) error {
	for {
		msg, err := nativemsg.Read(r, readLimit)
		if err != nil {
			return err
		}
		if err := nativemsg.Write(w, msg, writeLimit); err != nil {
			return err
		}
	}
}

// Manifest is a Firefox native messaging host manifest.
type Manifest struct {
	Name              string   `json:"name"`
	Description       string   `json:"description"`
	Path              string   `json:"path"`
	Type              string   `json:"type"`
	AllowedExtensions []string `json:"allowed_extensions"`
}

// NewManifest returns the manifest for the binary at path.
func NewManifest(path string) Manifest {
	return Manifest{
		Name: Name, Description: "talaria browser control", Path: path, Type: "stdio",
		AllowedExtensions: []string{ExtensionID},
	}
}

// SocketFromManifest returns the socket path that install wrote next to
// the manifest at manifestPath, or "" when there is none.
func SocketFromManifest(manifestPath string) string {
	dir := filepath.Dir(manifestPath)
	data, err := os.ReadFile(filepath.Join(dir, strings.TrimSuffix(filepath.Base(manifestPath), ".json")+".socket"))
	if err != nil {
		if data, err = os.ReadFile(filepath.Join(dir, SocketFileName)); err != nil {
			return ""
		}
	}
	p := strings.TrimSpace(string(data))
	if !filepath.IsAbs(p) {
		return ""
	}
	return p
}

// ManifestDir is where Firefox looks for per-user native host manifests,
// under home.
func ManifestDir(home string) string {
	if runtime.GOOS == "windows" {
		// Firefox finds it through the registry key that setup writes.
		return filepath.Join(home, "AppData", "Local", "talaria", "native-messaging-hosts")
	}
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, "Library", "Application Support", "Mozilla", "NativeMessagingHosts")
	}
	return filepath.Join(home, ".mozilla", "native-messaging-hosts")
}
