package cmd

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/daemonstate"
	"github.com/USA-RedDragon/talaria/internal/setup"
	"github.com/USA-RedDragon/talaria/protocol"
)

const (
	cfgFlag    = "--config"
	noKeyring  = "--store.keyring=false"
	stateFlag  = "--store.state-dir"
	exampleHub = "https://hub.example.com"
)

// taskRunner answers schtasks /Query with the task's status, or with an
// error when it is empty.
type taskRunner struct{ status string }

func (r taskRunner) Output(_ context.Context, _ []string, name string, args ...string) ([]byte, error) {
	if strings.HasSuffix(name, "schtasks.exe") && len(args) > 0 && args[0] == "/Query" {
		if r.status == "" {
			return []byte("ERROR: The system cannot find the file specified.\r\n"), errNoProgram
		}
		return []byte(`"\talaria","N/A","` + r.status + `"` + "\r\n"), nil
	}
	return nil, errNoProgram
}

func (taskRunner) Start(string, ...string) error { return errNoProgram }

func withWindowsTask(home, status string) Option {
	return func(b *base) {
		b.system = func() (*setup.System, error) {
			return &setup.System{
				GOOS: goosWindows, Home: home, ConfigDir: filepath.Join(home, "AppData", "Local"), CacheDir: filepath.Join(home, "AppData", "Local"),
				Run: taskRunner{status}, Getenv: func(string) string { return "" },
				LookPath: func(n string) (string, error) { return n, nil },
				In:       strings.NewReader(""), Out: &bytes.Buffer{}, Now: time.Now,
			}, nil
		}
	}
}

func writeEmptyConfig(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func runStatus(t *testing.T, status string) string {
	t.Helper()
	dir := t.TempDir()
	writeEmptyConfig(t, dir)
	root := NewCommand("0.9.0", "test", withWindowsTask(filepath.Join(dir, "home"), status))
	out := &bytes.Buffer{}
	root.SetOut(out)
	root.SetArgs([]string{"status", cfgFlag, filepath.Join(dir, "config.yaml"), noKeyring, stateFlag, filepath.Join(dir, "state")})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("status: %v\n%s", err, out)
	}
	return out.String()
}

func TestStatusSaysWhetherTheBackgroundTaskRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ status, want string }{
		{"Running", "Background service: scheduled task talaria is running"},
		{"Ready", "Background service: scheduled task talaria exists but is not running (Ready); run talaria setup to start it"},
		{"", "Background service: scheduled task talaria does not exist; run talaria setup to create and start it"},
	} {
		if out := runStatus(t, tc.status); !strings.Contains(out, tc.want) || !strings.HasPrefix(out, "talaria 0.9.0\n") {
			t.Errorf("status %q printed:\n%s\nwant %q", tc.status, out, tc.want)
		}
	}
}

func TestStatusSaysWhetherTheDaemonReachedTheHub(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	state := filepath.Join(dir, "state")
	if err := daemonstate.Write(state, daemonstate.State{PID: 4242, Hub: exampleHub, Connected: true}); err != nil {
		t.Fatal(err)
	}
	writeEmptyConfig(t, dir)
	root := NewCommand("0.9.0", "test", withWindowsTask(filepath.Join(dir, "home"), "Running"))
	out := &bytes.Buffer{}
	root.SetOut(out)
	root.SetArgs([]string{"status", cfgFlag, filepath.Join(dir, "config.yaml"), noKeyring, stateFlag, state})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatal(err)
	}
	if want := "Daemon: connected to https://hub.example.com (pid 4242)"; !strings.Contains(out.String(), want) {
		t.Errorf("status printed:\n%s\nwant %q", out, want)
	}
}

func TestWelcomeMarksTheDaemonConnected(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	h := newServerHermes()
	// The hub answers before the daemon has written its state file.
	h.welcome(protocol.Welcome{})
	if err := h.start(dir, daemonstate.State{PID: 1}); err != nil {
		t.Fatal(err)
	}
	st, err := daemonstate.Read(dir)
	if err != nil || !st.Connected {
		t.Fatalf("after start: %+v, %v", st, err)
	}
	dir2 := t.TempDir()
	h2 := newServerHermes()
	if err := h2.start(dir2, daemonstate.State{PID: 2}); err != nil {
		t.Fatal(err)
	}
	if st, _ := daemonstate.Read(dir2); st.Connected {
		t.Error("connected before any welcome")
	}
	h2.welcome(protocol.Welcome{})
	if st, err := daemonstate.Read(dir2); err != nil || !st.Connected {
		t.Errorf("after welcome: %+v, %v", st, err)
	}
}
