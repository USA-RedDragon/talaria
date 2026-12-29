package cmd

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/USA-RedDragon/talaria/internal/config"
	"github.com/USA-RedDragon/talaria/internal/daemonstate"
	"github.com/USA-RedDragon/talaria/internal/setup"
	"github.com/spf13/cobra"
)

// newStatusCommand is talaria status.
func newStatusCommand(b *base) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show this talaria's version, its background service and what is turned on",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := b.load()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if _, err := fmt.Fprintf(out, "talaria %s\n", b.version); err != nil {
				return err
			}
			for _, line := range b.serviceLines(cmd.Context(), cfg) {
				if _, err := fmt.Fprintln(out, line); err != nil {
					return err
				}
			}
			_, err = fmt.Fprintln(out, fstrackStatus(cmd.Context(), cfg))
			return err
		},
	}
}

// serviceLines say whether the background service (the systemd user
// service, launchd agent or Windows scheduled task) exists and runs, and
// whether its daemon has reached the hub.
func (b *base) serviceLines(ctx context.Context, cfg *config.Config) []string {
	sys, err := b.system()
	if err != nil {
		return nil
	}
	var lines []string
	svc, err := sys.NewService()
	if err == nil {
		err = svc.Available(ctx)
	}
	switch {
	case err != nil:
		lines = append(lines, fmt.Sprintf("Background service: none (%v)", err))
	default:
		lines = append(lines, serviceLine(svc.Name(), svc.Status(ctx)))
	}
	if _, stateDir, err := tokenStore(cfg); err == nil {
		lines = append(lines, daemonLine(stateDir))
	}
	return lines
}

func serviceLine(name string, st setup.ServiceStatus) string {
	switch {
	case st.Running:
		return fmt.Sprintf("Background service: %s is running", name)
	case st.Installed:
		state := ""
		if st.State != "" {
			state = " (" + st.State + ")"
		}
		return fmt.Sprintf("Background service: %s exists but is not running%s; run talaria setup to start it", name, state)
	default:
		return fmt.Sprintf("Background service: %s does not exist; run talaria setup to create and start it", name)
	}
}

func daemonLine(stateDir string) string {
	ds, err := daemonstate.Read(stateDir)
	switch {
	case errors.Is(err, daemonstate.ErrNotRunning):
		return "Daemon: not running"
	case err != nil:
		return fmt.Sprintf("Daemon: unknown (%v)", err)
	}
	process := fmt.Sprintf("pid %d", ds.PID)
	if ds.Version != "" {
		process += ", version " + ds.Version
	}
	if ds.Connected {
		return fmt.Sprintf("Daemon: connected to %s (%s)", ds.Hub, process)
	}
	return fmt.Sprintf("Daemon: running (%s), not connected to %s yet", process, strings.TrimSpace(ds.Hub))
}
