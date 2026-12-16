//go:build unix

package host_test

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/host"
	"github.com/USA-RedDragon/talaria/internal/browser/nativemsg"
)

const bin = "talaria"

func TestDiagnosticInvocation(t *testing.T) {
	const id = "ehdkilnabplbcibeojaohdgaohanpgdf"
	const fixtureSocket = "/fixture/socket"
	const origin = "chrome-extension://" + id + "/"
	t.Setenv(broker.SocketEnv, "")
	if _, _, ok := host.Invocation([]string{bin, origin}); ok {
		t.Fatal("accepted diagnostic without socket override")
	}
	for _, tc := range []struct {
		socket string
		args   []string
		ok     bool
	}{
		{"relative", []string{origin}, false},
		{fixtureSocket, []string{origin}, true},
		{fixtureSocket, []string{origin + "path"}, false},
		{fixtureSocket, []string{origin[:len(origin)-1]}, false},
		{fixtureSocket, []string{"chrome-extension://aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/"}, false},
		{fixtureSocket, []string{origin, "--parent-window=1"}, false},
		{fixtureSocket, []string{"/manifest.json", id}, false},
	} {
		t.Setenv(broker.SocketEnv, tc.socket)
		manifest, got, ok := host.Invocation(append([]string{bin}, tc.args...))
		if ok != tc.ok || ok && (manifest != "" || got != id) {
			t.Errorf("socket=%q args=%q: got %q %q %t", tc.socket, tc.args, manifest, got, ok)
		}
	}
}

func TestDiagnosticHost(t *testing.T) {
	// Keep the Unix socket path short even with a long TMPDIR.
	dir, err := os.MkdirTemp("", "hb")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "test.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	for _, override := range []string{"", sock + ".other"} {
		t.Setenv(broker.SocketEnv, override)
		err = host.Run(strings.NewReader(""), io.Discard, sock, broker.DiagnosticChromiumID)
		if !errors.Is(err, host.ErrWrongExtension) {
			t.Fatalf("override %q: %v", override, err)
		}
	}
	t.Setenv(broker.SocketEnv, sock)
	if err := host.Run(strings.NewReader(""), io.Discard, sock, broker.DiagnosticChromiumID); err != nil {
		t.Fatal(err)
	}
	c, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	raw, err := nativemsg.Read(c, nativemsg.MaxFromBrowser)
	if err != nil {
		t.Fatal(err)
	}
	var hello broker.Message
	if err := json.Unmarshal(raw, &hello); err != nil || hello.Type != broker.TypeHostHello || hello.ExtensionID != broker.DiagnosticChromiumID || hello.HostPID == 0 {
		t.Fatalf("host hello %s: %v", raw, err)
	}
}

func TestInvocation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		args []string
		ok   bool
	}{
		{[]string{bin, "/home/alice/.mozilla/native-messaging-hosts/hermes_device.json", host.ExtensionID}, true},
		{[]string{bin, "run"}, false},
		{[]string{bin, "relative.json", host.ExtensionID}, false},
		{[]string{bin, "browser", "install-host"}, false},
	}
	for _, c := range cases {
		_, id, ok := host.Invocation(c.args)
		if ok != c.ok || (ok && id != host.ExtensionID) {
			t.Errorf("Invocation(%q) = %q, %v", c.args, id, ok)
		}
	}
}

func TestManagedInvocationIsCIOnly(t *testing.T) {
	const id = "abcdefghijklmnopabcdefghijklmnop"
	const origin = "chrome-extension://" + id + "/"
	const sock = "/fixture/socket"
	t.Setenv(broker.SocketEnv, sock)
	if _, _, ok := host.Invocation([]string{bin, origin}); ok {
		t.Fatal("managed origin accepted in a build without the id")
	}
	if err := host.Run(strings.NewReader(""), io.Discard, sock, id); !errors.Is(err, host.ErrWrongExtension) {
		t.Fatalf("Run without the build id: %v", err)
	}
	for _, tc := range []struct {
		socket string
		args   []string
		ok     bool
	}{
		{sock, []string{origin}, true},
		{"relative", []string{origin}, false},
		{"", []string{origin}, false},
		{sock, []string{origin + "x"}, false},
		{sock, []string{origin[:len(origin)-1]}, false},
		{sock, []string{"chrome-extension://pppppppppppppppppppppppppppppppp/"}, false},
		{sock, []string{origin, "--parent-window=1"}, false},
		{sock, []string{"/manifest.json", id}, false},
	} {
		t.Setenv(broker.SocketEnv, tc.socket)
		manifest, got, ok := host.InvocationFor(append([]string{bin}, tc.args...), id)
		if ok != tc.ok || ok && (manifest != "" || got != id) {
			t.Errorf("socket=%q args=%q: %q %q %t", tc.socket, tc.args, manifest, got, ok)
		}
	}
	// A malformed build value enables nothing.
	t.Setenv(broker.SocketEnv, sock)
	for _, bad := range []string{"short", "ABCDEFGHIJKLMNOPABCDEFGHIJKLMNOP", "qbcdefghijklmnopabcdefghijklmnop", broker.DiagnosticChromiumID} {
		if _, got, ok := host.InvocationFor([]string{bin, "chrome-extension://" + bad + "/"}, bad); ok && got != broker.DiagnosticChromiumID {
			t.Errorf("accepted malformed id %q", bad)
		}
	}
	t.Setenv(broker.SocketEnv, sock+".other")
	if err := host.RunFor(strings.NewReader(""), io.Discard, sock, id, id); !errors.Is(err, host.ErrWrongExtension) {
		t.Fatalf("Run with a socket that is not the override: %v", err)
	}
}
