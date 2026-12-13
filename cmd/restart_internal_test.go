package cmd

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const testUnit = "talaria.service"

// TestRestartIntoAsksTheServiceManager is the restart after an auto-update
// under a systemd service: the daemon asks systemd to restart its own unit,
// which starts the new release at once, instead of exiting 75 and waiting
// out the unit's RestartSec (5 s with no device).
func TestRestartIntoAsksTheServiceManager(t *testing.T) {
	t.Parallel()
	var unit string
	exited := -1
	b := &base{
		serviceUnit: func() string { return testUnit },
		restartUnit: func(_ context.Context, u string) error { unit = u; return nil },
		exit:        func(code int) { exited = code },
	}
	// The service manager's stop of the restart: SIGTERM ends ctx.
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(20*time.Millisecond, cancel)
	b.restartInto(ctx, "v9.9.9")
	if unit != testUnit {
		t.Errorf("restarted unit %q, want talaria.service", unit)
	}
	if exited != -1 {
		t.Errorf("exited %d; want a normal return once the service manager stops the daemon", exited)
	}
}

func TestRestartIntoExitsWithoutAUnit(t *testing.T) {
	t.Parallel()
	exited := -1
	b := &base{
		serviceUnit: func() string { return "" },
		restartUnit: func(context.Context, string) error { t.Error("restartUnit called without a unit"); return nil },
		exit:        func(code int) { exited = code },
	}
	b.restartInto(context.Background(), "v9.9.9")
	if exited != exitRestart {
		t.Errorf("exit %d, want %d", exited, exitRestart)
	}
}

func TestRestartIntoFallsBackWhenTheRestartFails(t *testing.T) {
	t.Parallel()
	exited := -1
	b := &base{
		serviceUnit: func() string { return testUnit },
		restartUnit: func(context.Context, string) error { return errors.New("no bus") },
		exit:        func(code int) { exited = code },
	}
	b.restartInto(context.Background(), "v9.9.9")
	if exited != exitRestart {
		t.Errorf("exit %d, want %d", exited, exitRestart)
	}
}

func TestServiceUnitFromCgroup(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for content, want := range map[string]string{
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/talaria.service\n":       testUnit,
		"0::/user.slice/user-1000.slice/user@1000.service/app.slice/talaria-e2e-1.service\n": "talaria-e2e-1.service",
		"0::/user.slice/user-1000.slice/session-3.scope\n":                                   "",
		"": "",
	} {
		p := filepath.Join(dir, "cgroup")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := serviceUnit(p); got != want {
			t.Errorf("serviceUnit(%q) = %q, want %q", content, got, want)
		}
	}
}
