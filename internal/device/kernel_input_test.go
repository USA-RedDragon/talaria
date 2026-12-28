//go:build unix

package device_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/executor"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
)

const kernelInput = "kernel_input"
const kernelID = "kernel"
const kernelRead = `IFS= read -r line && printf '%s\n' "$line"`
const kernelReady = "ready\n"
const kernelWait = `printf 'ready\n'; exec sleep 60`

func sendKernelExec(ctx context.Context, conn *websocket.Conn, root, script string, stdin *string) {
	writeJSON(ctx, conn, protocol.Exec{Type: protocol.TypeExec, ID: kernelID, Cwd: root, Cmd: script, Stdin: stdin, KernelInput: true})
}

func sendKernelInput(ctx context.Context, conn *websocket.Conn, id, data string) {
	writeJSON(ctx, conn, protocol.KernelInput{Type: kernelInput, ID: id, Data: data})
}

func TestKernelInputStreamsRawBytes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	finished := make(chan struct{})
	f := &fakeHub{capabilities: []string{kernelInput}, handler: func(ctx context.Context, conn *websocket.Conn, hello protocol.Hello) {
		defer close(finished)
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		if !slices.Contains(hello.Capabilities, kernelInput) {
			t.Error("hello did not offer kernel_input")
		}
		sendKernelExec(ctx, conn, root, `printf 'ready\n'; IFS= read -r line && printf '%s\n' "$line"; IFS= read -r line && printf '%s\n' "$line"`, nil)
		sendKernelInput(ctx, conn, kernelID, " café\\x ")
		sendKernelInput(ctx, conn, kernelID, "続\n")
		waitOutput(ctx, t, conn, kernelID, "ready\n café\\x 続\n")
		const next = "second request\n"
		sendKernelInput(ctx, conn, kernelID, next)
		got := readUntilExit(ctx, t, conn, kernelID)
		if got.output != next || got.exit.Code != 0 {
			t.Errorf("second line and exit = %+v", got)
		}
	}}
	srv := serve(t, f)
	start(t, options(t, srv.URL, root))
	wait(t, finished)
}

func TestKernelInputNegotiationRefusesInvalidExec(t *testing.T) {
	t.Parallel()
	static := "forbidden"
	for _, tc := range []struct {
		name    string
		version int
		caps    []string
		stdin   *string
	}{
		{name: "missing capability", version: 3},
		{name: "version two", version: 2, caps: []string{kernelInput}},
		{name: "static stdin", version: 3, caps: []string{kernelInput}, stdin: &static},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			finished := make(chan struct{})
			f := &fakeHub{version: tc.version, capabilities: tc.caps, handler: func(ctx context.Context, conn *websocket.Conn, _ protocol.Hello) {
				defer close(finished)
				ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
				defer cancel()
				sendKernelExec(ctx, conn, root, `printf 'must not run\n'`, tc.stdin)
				got := readUntilExit(ctx, t, conn, kernelID)
				if got.exit.Code != protocol.ExitRefused || got.output != "" || !strings.Contains(got.exit.Error, "kernel input") {
					t.Errorf("refusal = %+v", got)
				}
			}}
			srv := serve(t, f)
			start(t, options(t, srv.URL, root))
			wait(t, finished)
		})
	}
}

func TestKernelInputResumeAfterDrop(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	finished := make(chan struct{})
	f := &resumeHub{grace: 30, caps: []string{kernelInput}}
	f.resumeFor = func(n int32) []protocol.ResumeCommand {
		if n == 2 {
			return []protocol.ResumeCommand{{ID: kernelID, Offset: int64(len(kernelReady))}}
		}
		return nil
	}
	f.handle = func(ctx context.Context, n int32, conn *websocket.Conn) {
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		switch n {
		case 1:
			sendKernelExec(ctx, conn, root, `printf 'ready\n'; `+kernelRead, nil)
			waitOutput(ctx, t, conn, kernelID, kernelReady)
			sendKernelInput(ctx, conn, kernelID, "before-")
			_ = conn.Close(websocket.StatusGoingAway, "drop fixture")
		case 2:
			defer close(finished)
			sendKernelInput(ctx, conn, kernelID, "after\n")
			got := readResumed(ctx, t, conn, kernelID)
			if len(got.outputs) != 1 || got.outputs[0].Data != "before-after\n" || got.outputs[0].Offset != int64(len(kernelReady)) || got.exit.Code != 0 {
				t.Errorf("resume = %+v", got)
			}
		}
	}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	start(t, options(t, srv.URL, root))
	wait(t, finished)
}

func TestKernelInputHandoff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		caps []string
	}{
		{name: "negotiated", caps: []string{kernelInput}},
		{name: "not negotiated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			finished := make(chan struct{})
			f := &fakeHub{grace: 30, capabilities: []string{kernelInput}, handler: func(ctx context.Context, conn *websocket.Conn, _ protocol.Hello) {
				defer close(finished)
				ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
				defer cancel()
				sendKernelExec(ctx, conn, root, `printf 'ready\n'; `+kernelRead, nil)
				waitOutput(ctx, t, conn, kernelID, kernelReady)
				kernelHandoff(ctx, t, conn, tc.caps)
				sendKernelInput(ctx, conn, kernelID, "successor\n")
				got := readUntilExit(ctx, t, conn, kernelID)
				if len(tc.caps) == 0 {
					if got.exit.Code != protocol.ExitLost || got.output != "" || !strings.Contains(got.exit.Error, "kernel input") {
						t.Errorf("unnegotiated handoff = %+v", got)
					}
				} else if got.output != "successor\n" || got.exit.Code != 0 {
					t.Errorf("handoff = %+v", got)
				}
			}}
			srv := serve(t, f)
			start(t, options(t, srv.URL, root))
			wait(t, finished)
		})
	}
}

func kernelHandoff(ctx context.Context, t *testing.T, conn *websocket.Conn, caps []string) {
	t.Helper()
	const boundary = "kernel-boundary"
	writeJSON(ctx, conn, protocol.ExecHandoff{Type: protocol.TypeExecHandoff, ID: boundary})
	for {
		kind, data, err := readMsg(ctx, conn)
		if err != nil {
			t.Errorf("new hello: %v", err)
			return
		}
		if kind != protocol.TypeHello {
			continue
		}
		var h protocol.Hello
		if json.Unmarshal(data, &h) != nil || h.HandoffID != boundary {
			t.Errorf("handoff hello = %+v", h)
		}
		break
	}
	writeJSON(ctx, conn, protocol.Welcome{Type: protocol.TypeWelcome, Version: protocol.Version, Name: testName, GraceSeconds: 30, Capabilities: caps})
	writeJSON(ctx, conn, protocol.Resume{Type: protocol.TypeResume, Commands: []protocol.ResumeCommand{{ID: kernelID, Offset: int64(len(kernelReady))}}})
}

func TestKernelInputKeepsCommandScopeAndOwnerWithSpool(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	spoolDir := t.TempDir()
	fixture := filepath.Join(root, "scope-run")
	if err := os.WriteFile(fixture, []byte(`#!/bin/sh
while [ "$1" != -- ]; do
    case "$1" in --unit=*) unit=${1#--unit=};; esac
    shift
done
shift
test -f "$TEST_SCOPE_OWNERS/$unit.json" || exit 12
printf '%s\n' "$unit"
exec "$@"
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fixture, 0o700); err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{})
	owner := protocol.Owner{Chat: "kernel-chat", By: "kernel-agent", Session: "kernel-session"}
	f := &fakeHub{capabilities: []string{kernelInput}, handler: func(ctx context.Context, conn *websocket.Conn, _ protocol.Hello) {
		defer close(finished)
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		writeJSON(ctx, conn, protocol.Exec{Type: protocol.TypeExec, ID: kernelID, Cwd: root, Cmd: kernelRead, Owner: &owner, KernelInput: true})
		sendKernelInput(ctx, conn, kernelID, "through-scope\n")
		got := readUntilExit(ctx, t, conn, kernelID)
		unit, output, _ := strings.Cut(got.output, "\n")
		if !strings.HasPrefix(unit, "talaria-cmd-") || !strings.HasSuffix(unit, ".scope") || output != "through-scope\n" || got.exit.Code != 0 {
			t.Errorf("scope wrapped command = %+v", got)
			return
		}
		var recorded executor.Owner
		data, err := os.ReadFile(filepath.Join(spoolDir, "owners", unit+".json"))
		if err != nil || json.Unmarshal(data, &recorded) != nil || recorded != (executor.Owner{Chat: owner.Chat, By: owner.By, Session: owner.Session}) {
			t.Errorf("scope owner = %+v, read error %v", recorded, err)
		}
	}}
	srv := serve(t, f)
	opts := options(t, srv.URL, root)
	opts.Env = append(os.Environ(), "TEST_SCOPE_OWNERS="+filepath.Join(spoolDir, "owners"))
	opts.Scope = &executor.Scope{SystemdRun: fixture, Systemctl: "/usr/bin/false"}
	opts.Spool = &executor.Spool{Dir: filepath.Join(spoolDir, "commands"), Scope: opts.Scope}
	if err := os.Mkdir(opts.Spool.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	start(t, opts)
	wait(t, finished)
}

func TestKernelInputBlockedPipeDoesNotBlockLeg(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	finished := make(chan struct{})
	f := &fakeHub{capabilities: []string{kernelInput}, handler: func(ctx context.Context, conn *websocket.Conn, _ protocol.Hello) {
		defer close(finished)
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		sendKernelExec(ctx, conn, root, kernelWait, nil)
		waitOutput(ctx, t, conn, kernelID, kernelReady)
		data := strings.Repeat("a", 4<<20)
		sendKernelInput(ctx, conn, kernelID, data)
		assertKernelLegPong(ctx, t, conn)
		sendKernelInput(ctx, conn, kernelID, data)
		sendKernelInput(ctx, conn, kernelID, data)
		got := readUntilExit(ctx, t, conn, kernelID)
		if !got.exit.Killed || got.exit.Code != protocol.ExitKilled || !strings.Contains(got.exit.Error, "queue overflow") {
			t.Errorf("overflow exit = %+v", got)
		}
		assertKernelLegPong(ctx, t, conn)
	}}
	srv := serve(t, f)
	start(t, options(t, srv.URL, root))
	wait(t, finished)
}

func TestKernelInputChecksDecodedUTF8ByteLimit(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	finished := make(chan struct{})
	f := &fakeHub{capabilities: []string{kernelInput}, handler: func(ctx context.Context, conn *websocket.Conn, _ protocol.Hello) {
		defer close(finished)
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		sendKernelExec(ctx, conn, root, kernelWait, nil)
		waitOutput(ctx, t, conn, kernelID, kernelReady)
		data := strings.Repeat("é", (4<<20)/2+1)
		sendKernelInput(ctx, conn, "unknown", data)
		assertKernelLegPong(ctx, t, conn)
		sendKernelInput(ctx, conn, kernelID, data)
		got := readUntilExit(ctx, t, conn, kernelID)
		if !got.exit.Killed || got.exit.Code != protocol.ExitKilled || !strings.Contains(got.exit.Error, "exceeds 4 MiB") {
			t.Errorf("oversized frame exit = %+v", got)
		}
		assertKernelLegPong(ctx, t, conn)
	}}
	srv := serve(t, f)
	start(t, options(t, srv.URL, root))
	wait(t, finished)
}

func TestKernelInputKillUnblocksWriter(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	finished := make(chan struct{})
	f := &fakeHub{capabilities: []string{kernelInput}, handler: func(ctx context.Context, conn *websocket.Conn, _ protocol.Hello) {
		defer close(finished)
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		sendKernelExec(ctx, conn, root, kernelWait, nil)
		waitOutput(ctx, t, conn, kernelID, kernelReady)
		sendKernelInput(ctx, conn, kernelID, strings.Repeat("x", 4<<20))
		assertKernelLegPong(ctx, t, conn)
		writeJSON(ctx, conn, protocol.Kill{Type: protocol.TypeKill, ID: kernelID})
		got := readUntilExit(ctx, t, conn, kernelID)
		if !got.exit.Killed || got.exit.Code != protocol.ExitKilled || got.exit.Error != "" {
			t.Errorf("explicit kill exit = %+v", got)
		}
		sendKernelInput(ctx, conn, kernelID, "after exit\n")
		assertKernelLegPong(ctx, t, conn)
	}}
	srv := serve(t, f)
	start(t, options(t, srv.URL, root))
	wait(t, finished)
}

func assertKernelLegPong(ctx context.Context, t *testing.T, conn *websocket.Conn) {
	t.Helper()
	const seq = 317
	writeJSON(ctx, conn, protocol.Ping{Type: protocol.TypePing, Seq: seq})
	for {
		kind, data, err := readMsg(ctx, conn)
		if err != nil {
			t.Errorf("leg did not answer ping while kernel input was queued: %v", err)
			return
		}
		if kind == protocol.TypeExit {
			t.Errorf("command exited before pong: %s", data)
			return
		}
		if kind == protocol.TypePong {
			var got protocol.Ping
			if json.Unmarshal(data, &got) != nil || got.Seq != seq {
				t.Errorf("pong = %+v", got)
			}
			return
		}
	}
}
