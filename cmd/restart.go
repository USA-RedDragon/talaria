package cmd

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// restartWait is how long the daemon waits for the service manager to stop
// it after it asked for a restart of its unit.
const restartWait = 15 * time.Second

const updateShutdownGrace = 30 * time.Second

type updateShutdown struct {
	grace   time.Duration
	expired func(string)
}

func (u updateShutdown) arm(ctx context.Context, tag string) {
	if u.expired == nil {
		return
	}
	t := time.AfterFunc(u.grace, func() {
		if ctx.Err() == nil {
			u.expired(tag)
		}
	})
	context.AfterFunc(ctx, func() { t.Stop() })
}

// restartInto ends the daemon so that the new release tag runs. Under a
// systemd service it asks systemd to restart its own unit: systemd stops this
// process (SIGTERM ends ctx) and starts the new binary at once. Exiting with
// exitRestart instead leaves the device away for the unit's RestartSec, so
// that is only the fallback, when there is no unit or the restart cannot be
// asked for or does not come.
func (b *base) restartInto(ctx context.Context, tag string) {
	if unit := b.serviceUnit(); unit != "" {
		err := b.restartUnit(ctx, unit)
		if err == nil {
			slog.Info("Restarting the service into the new release", "new", tag, "unit", unit)
			t := time.NewTimer(restartWait)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				slog.Warn("The service manager did not restart the service", "unit", unit, "waited", restartWait)
			}
		} else {
			slog.Warn("Could not ask the service manager for a restart", "unit", unit, "error", err)
		}
	}
	slog.Info("Exiting so that the service starts the new release", "new", tag)
	b.exit(exitRestart)
}

// serviceUnit is the systemd service unit in the cgroup file at path (Linux
// /proc/self/cgroup), "" when the process runs in none.
func serviceUnit(path string) string {
	data, err := os.ReadFile(path) //nolint:gosec // /proc/self/cgroup, or a test's file
	if err != nil {
		return ""
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if cg, ok := strings.CutPrefix(line, "0::"); ok {
			if unit := filepath.Base(strings.TrimSpace(cg)); strings.HasSuffix(unit, ".service") && !strings.HasPrefix(unit, "user@") {
				return unit
			}
		}
	}
	return ""
}

// restartUnit asks the user's systemd to restart unit without waiting for the
// job, which stops this process.
func restartUnit(ctx context.Context, unit string) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return exec.CommandContext(cctx, "systemctl", "--user", "--no-block", "restart", unit).Run()
}
