package executor_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/executor"
	"github.com/USA-RedDragon/talaria/internal/fstrack"
)

// TestTracedCommandEndToEnd runs a command in a real systemd user scope
// under a running file tracking service. It needs the service's socket in
// TALARIA_FSTRACK_E2E_SOCKET, for example after talaria fstrack install:
//
//	TALARIA_FSTRACK_E2E_SOCKET=/run/talaria-fstrack/fstrack.sock go test ./internal/executor -run EndToEnd
func TestTracedCommandEndToEnd(t *testing.T) {
	t.Parallel()
	sock := os.Getenv("TALARIA_FSTRACK_E2E_SOCKET")
	if sock == "" {
		t.Skip("set TALARIA_FSTRACK_E2E_SOCKET to a running file tracking service's socket")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	scope, err := executor.NewScope(ctx, executor.SystemProbe(os.Environ()), 0, 0)
	if err != nil {
		t.Skipf("no systemd user scope: %v", err)
	}
	work := t.TempDir()
	outside := filepath.Join(work, "outside")
	sp := newSpool(t, t.TempDir(), scope)
	sp.Tracer = &fstrack.Tracer{Socket: sock}
	p, err := sp.Start("e2e", "bash", executor.Request{Cwd: work, Env: os.Environ(), Scope: scope,
		Cmd: "mkdir -p made/deep && echo x > made/deep/f && echo y > file && sleep 0.3"}, func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	res := waitResult(t, p)
	if res.Trace == nil {
		t.Fatal("no trace")
	}
	got := make([]string, 0, len(res.Trace.Created))
	for _, c := range res.Trace.Created {
		got = append(got, c.Path)
	}
	want := []string{filepath.Join(work, "file"), filepath.Join(work, "made")}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] || res.Trace.Incomplete {
		t.Errorf("created %q incomplete %v, want %q", got, res.Trace.Incomplete, want)
	}
}
