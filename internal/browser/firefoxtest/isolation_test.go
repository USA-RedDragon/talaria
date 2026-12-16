//go:build unix

package firefoxtest_test

import (
	"context"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/host"
)

// privateEnv checks the environment a test browser starts with: HOME, the
// XDG directories, TMPDIR and the native host's socket all lie inside root,
// so the native host manifest it finds and the daemon socket it dials can
// only be the fixture's, never the user's own talaria daemon.
func privateEnv(root string, env []string) error {
	u, err := user.Current()
	if err != nil {
		return err
	}
	if !filepath.IsAbs(root) || inside(root, u.HomeDir) {
		return fmt.Errorf("fixture root %s holds the user's home %s", root, u.HomeDir)
	}
	seen := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if _, dup := seen[k]; dup {
			return fmt.Errorf("%s is set twice", k)
		}
		seen[k] = v
	}
	for _, k := range []string{"HOME", "TMPDIR", broker.SocketEnv} {
		if _, ok := seen[k]; !ok {
			return fmt.Errorf("%s is not set: the browser would find the user's own", k)
		}
	}
	for k, v := range seen {
		private := k == "HOME" || k == "TMPDIR" || k == broker.SocketEnv ||
			(strings.HasPrefix(k, "XDG_") && strings.HasSuffix(k, "_HOME"))
		if private && (!filepath.IsAbs(v) || !inside(root, v)) {
			return fmt.Errorf("%s=%s is not inside the fixture root %s", k, v, root)
		}
	}
	if host.ManifestDir(seen["HOME"]) == host.ManifestDir(u.HomeDir) {
		return fmt.Errorf("the native host manifest directory is the user's own")
	}
	return nil
}

// inside reports whether path is dir or below it.
func inside(dir, path string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// realHome is the user's home from the password database, which a test's
// HOME cannot hide.
func realHome(t *testing.T) string {
	t.Helper()
	u, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	return u.HomeDir
}

func TestPrivateEnvRefusesTheRealDaemon(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	sock := filepath.Join(root, "state", broker.SocketName)
	good := []string{"HOME=" + home, "TMPDIR=" + filepath.Join(root, "tmp"), "PATH=/usr/bin",
		"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), broker.SocketEnv + "=" + sock}
	if err := privateEnv(root, good); err != nil {
		t.Fatalf("private fixture refused: %v", err)
	}
	other := t.TempDir()
	for name, env := range map[string][]string{
		"HOME outside":       replace(good, "HOME=", "HOME="+other),
		"HOME missing":       replace(good, "HOME=", ""),
		"HOME relative":      replace(good, "HOME=", "HOME=home"),
		"HOME escapes":       replace(good, "HOME=", "HOME="+filepath.Join(root, "..", "x")),
		"HOME twice":         append(append([]string{}, good...), "HOME="+other),
		"socket missing":     replace(good, broker.SocketEnv+"=", ""),
		"socket outside":     replace(good, broker.SocketEnv+"=", broker.SocketEnv+"="+filepath.Join(other, broker.SocketName)),
		"TMPDIR outside":     replace(good, "TMPDIR=", "TMPDIR="+other),
		"XDG config outside": replace(good, "XDG_CONFIG_HOME=", "XDG_CONFIG_HOME="+other),
		"root is real home":  nil,
	} {
		r := root
		if env == nil {
			// Everything inside "root", but root is the user's own home.
			r = realHome(t)
			env = []string{"HOME=" + r, "TMPDIR=" + filepath.Join(r, "tmp"),
				broker.SocketEnv + "=" + filepath.Join(r, ".local", "state", "talaria", broker.SocketName)}
		}
		if err := privateEnv(r, env); err == nil {
			t.Errorf("%s: accepted %v", name, env)
		}
	}
}

func replace(env []string, prefix, with string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		if strings.HasPrefix(kv, prefix) {
			if with != "" {
				out = append(out, with)
			}
			continue
		}
		out = append(out, kv)
	}
	return out
}

// fixtureRoot returns the private root of one browser fixture. The daemon
// socket lives under it, and a Unix socket path may be at most 103 bytes,
// so the root cannot be t.TempDir(): that embeds the test name and the
// whole TMPDIR, which on CI or a long cache path already overflows. It is
// an mkdtemp with a fixed-length name under the first of TMPDIR,
// XDG_RUNTIME_DIR and /dev/shm that leaves room for the socket. Where
// those are absent (macOS has no XDG_RUNTIME_DIR or /dev/shm) it falls
// back to the OS's own temp directory as it was when the test binary
// started, before any test overrode TMPDIR. That is short on macOS
// (/var/folders/..). Linux never takes it: /tmp is RAM there.
func fixtureRoot(t *testing.T) string {
	t.Helper()
	tail := filepath.Join("state", broker.SocketName)
	var tried []string
	bases := []string{os.TempDir(), os.Getenv("XDG_RUNTIME_DIR"), "/dev/shm"}
	if runtime.GOOS != "linux" {
		bases = append(bases, startupTempDir)
	}
	for _, base := range bases {
		if !filepath.IsAbs(base) {
			continue
		}
		// mkdtemp adds "tf" and a number of up to 10 digits.
		if len(filepath.Join(base, "tf0123456789", tail)) > maxSocketPath {
			tried = append(tried, base)
			continue
		}
		root, err := os.MkdirTemp(base, "tf")
		if err != nil {
			tried = append(tried, base)
			continue
		}
		t.Cleanup(func() { _ = os.RemoveAll(root) }) //nolint:gosec // root is this function's own mkdtemp
		return root
	}
	t.Fatalf("no private directory short enough for a %s socket: tried %v", broker.SocketName, tried)
	return ""
}

// startupTempDir is the temp directory before any test sets TMPDIR.
var startupTempDir = os.TempDir() //nolint:gochecknoglobals // read once, before any test sets TMPDIR

// maxSocketPath is the longest Unix socket path Linux and macOS accept.
const maxSocketPath = 103

func TestFixtureRootKeepsTheSocketPathShort(t *testing.T) {
	// A root as long as a deep CI cache path, and a test name to match.
	long := filepath.Join(t.TempDir(), strings.Repeat("deep-cache-dir-", 8))
	if err := os.MkdirAll(long, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", long)
	name := strings.Repeat("TestAVeryLongFirefoxEndToEndScenarioName", 3)
	t.Run(name, func(t *testing.T) {
		root := fixtureRoot(t)
		sock := filepath.Join(root, "state", broker.SocketName)
		if len(sock) > maxSocketPath {
			t.Fatalf("socket path is %d bytes, over %d: %s", len(sock), maxSocketPath, sock)
		}
		if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
			t.Fatal(err)
		}
		b, err := broker.Listen(broker.Options{Path: sock, ExtensionID: "x@y"})
		if err != nil {
			t.Fatalf("listen: %v", err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		served := make(chan struct{})
		go func() { _ = b.Serve(ctx); close(served) }()
		t.Cleanup(func() { cancel(); <-served })
		home := filepath.Join(root, "home")
		env := []string{"HOME=" + home, "TMPDIR=" + filepath.Join(root, "tmp"), "PATH=/usr/bin",
			broker.SocketEnv + "=" + sock}
		if err := privateEnv(root, env); err != nil {
			t.Fatalf("privateEnv refused the short root: %v", err)
		}
	})
}
