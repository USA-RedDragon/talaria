package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/USA-RedDragon/talaria/internal/config"
	"github.com/USA-RedDragon/talaria/internal/fstrack"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

// errNotLinux is returned by the fstrack commands elsewhere.
var errNotLinux = errors.New("file tracking needs Linux")

// errNotConfirmed is returned when the user did not confirm an install.
var errNotConfirmed = errors.New("not installed")

func newFstrackCommand(b *base) *cobra.Command {
	c := &cobra.Command{
		Use:   "fstrack",
		Short: "Optional file tracking: exactly which files agent commands create (docs/guides/file-tracking.md)",
	}
	var yes bool
	install := &cobra.Command{
		Use:   installCommand,
		Short: "Install the file tracking service (runs as root; asks first, and asks sudo for your password)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := b.load()
			if err != nil {
				return err
			}
			return b.fstrackInstall(cmd, cfg, yes)
		},
	}
	install.Flags().BoolVarP(&yes, "yes", "y", false, "Do not ask; for scripts")
	uninstall := &cobra.Command{
		Use:   "uninstall",
		Short: "Stop and remove the file tracking service",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if runtime.GOOS != goosLinux {
				return errNotLinux
			}
			if os.Geteuid() != 0 {
				return sudoSelf(cmd, "fstrack", "uninstall")
			}
			in := installerFor(cmd.Context(), nil, "")
			if err := in.Uninstall(); err != nil {
				return err
			}
			_, err := fmt.Fprintln(cmd.OutOrStdout(), "Removed the file tracking service. Talaria now counts only what the file tools write and the paths commands name.")
			return err
		},
	}
	serve := &cobra.Command{
		Use:    "serve",
		Short:  "Run the file tracking service (systemd runs this as root)",
		Args:   cobra.NoArgs,
		Hidden: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := b.load()
			if err != nil {
				return err
			}
			ctx, stop := signalContext(cmd.Context())
			defer stop()
			return fstrackServe(ctx, cfg, b.version)
		},
	}
	status := &cobra.Command{
		Use:   "status",
		Short: "Say whether file tracking is on, and how",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := b.load()
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), fstrackStatus(cmd.Context(), cfg))
			return err
		},
	}
	c.AddCommand(install, uninstall, serve, status)
	return c
}

// newStatusCommand is talaria status.
func newStatusCommand(b *base) *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show this talaria's version and what is turned on",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := b.load()
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "talaria %s\n%s\n", b.version, fstrackStatus(cmd.Context(), cfg))
			return err
		},
	}
}

func installerFor(ctx context.Context, cfg *config.Config, exe string) *fstrack.Installer {
	in := &fstrack.Installer{Exe: exe, Mode: "auto", RingSizeMiB: 64, Systemctl: func(args ...string) error {
		out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
		if err != nil {
			return fmt.Errorf("systemctl %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
		}
		return nil
	}}
	if cfg != nil {
		in.Mode, in.RingSizeMiB = cfg.Fstrack.Mode, cfg.Fstrack.RingSizeMiB
	}
	return in
}

func (b *base) fstrackInstall(cmd *cobra.Command, cfg *config.Config, yes bool) error {
	if runtime.GOOS != goosLinux {
		return errNotLinux
	}
	exe, err := b.executable()
	if err != nil {
		return err
	}
	in := installerFor(cmd.Context(), cfg, exe)
	out := cmd.OutOrStdout()
	if os.Geteuid() != 0 {
		in.Explain(out)
		if !yes {
			ok, err := confirm(cmd.InOrStdin(), out, "Install it? [y/N] ")
			if err != nil {
				return err
			}
			if !ok {
				return errNotConfirmed
			}
		}
		return sudoSelf(cmd, "fstrack", installCommand, "--yes",
			"--fstrack.mode="+cfg.Fstrack.Mode, "--fstrack.ring-size-mib="+strconv.FormatUint(uint64(cfg.Fstrack.RingSizeMiB), 10))
	}
	changed, err := in.Install()
	if err != nil {
		return err
	}
	if !changed {
		_, _ = fmt.Fprintln(out, "The file tracking service was already installed and up to date.")
	} else {
		_, _ = fmt.Fprintln(out, "Installed and started the file tracking service.")
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
	defer cancel()
	_, err = fmt.Fprintln(out, waitStatus(ctx, cfg))
	return err
}

// confirm asks a yes or no question on a terminal.
func confirm(in io.Reader, out io.Writer, q string) (bool, error) {
	if f, ok := in.(*os.File); !ok || !term.IsTerminal(int(f.Fd())) { //nolint:gosec // a file descriptor
		return false, errors.New("not a terminal: run again with --yes to install without asking")
	}
	_, _ = fmt.Fprint(out, q)
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	a := strings.ToLower(strings.TrimSpace(line))
	return a == "y" || a == "yes", nil
}

// sudoSelf runs this binary with args as root through sudo, which may ask
// for the user's password.
func sudoSelf(cmd *cobra.Command, args ...string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	c := exec.CommandContext(cmd.Context(), "sudo", append([]string{"--", exe}, args...)...) //nolint:gosec // this program, with fixed arguments
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, cmd.OutOrStdout(), cmd.ErrOrStderr()
	return c.Run()
}

// waitStatus waits for a just started service to answer, then says how
// it runs.
func waitStatus(ctx context.Context, cfg *config.Config) string {
	for {
		c, err := fstrack.Dial(ctx, cfg.Fstrack.Socket)
		if err == nil {
			_ = c.Close()
			return fstrackStatus(ctx, cfg)
		}
		select {
		case <-ctx.Done():
			return fstrackStatus(context.WithoutCancel(ctx), cfg)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// fstrackStatus is the one line about file tracking that talaria status
// and talaria fstrack status print.
func fstrackStatus(ctx context.Context, cfg *config.Config) string {
	if runtime.GOOS != goosLinux {
		return "file tracking: not available on " + runtime.GOOS
	}
	installed := (&fstrack.Installer{}).Installed()
	dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c, err := fstrack.Dial(dctx, cfg.Fstrack.Socket)
	switch {
	case err != nil && !installed:
		return "file tracking: off (opt in with talaria fstrack install)"
	case err != nil:
		return "file tracking: installed but not answering (" + err.Error() + "); see journalctl -u " + fstrack.UnitName
	}
	defer c.Close()
	switch {
	case c.Mode() == fstrack.ModeUnavailable:
		return "file tracking: unavailable on this kernel (" + c.Reason() + "); commands are counted from the paths they name"
	case !cfg.Fstrack.Enabled:
		return "file tracking: the service runs, but fstrack.enabled is false in this talaria's config"
	}
	return fmt.Sprintf("file tracking: on (%s, service %s)", c.Mode(), c.ServerVersion())
}

// updateFstrack updates an installed service to the binary at target,
// after talaria update. It needs sudo; it never installs a service that
// was not there.
func updateFstrack(cmd *cobra.Command, target, tag string) {
	if runtime.GOOS != goosLinux || !(&fstrack.Installer{}).Installed() {
		return
	}
	out := cmd.OutOrStdout()
	ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
	c, err := fstrack.Dial(ctx, fstrack.DefaultSocket)
	cancel()
	if err == nil {
		v := c.ServerVersion()
		_ = c.Close()
		if v == strings.TrimPrefix(tag, "v") || v == tag {
			return
		}
	}
	_, _ = fmt.Fprintln(out, "Updating the file tracking service (sudo may ask for your password).")
	args := []string{"--", target, "fstrack", installCommand, "--yes"}
	if f, ok := cmd.InOrStdin().(*os.File); !ok || !term.IsTerminal(int(f.Fd())) { //nolint:gosec // a file descriptor
		args = append([]string{"-n"}, args...)
	}
	s := exec.CommandContext(cmd.Context(), "sudo", args...) //nolint:gosec // target is the binary update just installed
	s.Stdin, s.Stdout, s.Stderr = os.Stdin, out, cmd.ErrOrStderr()
	if err := s.Run(); err != nil {
		_, _ = fmt.Fprintf(out, "The file tracking service was not updated (%v). Update it with: sudo %s fstrack install --yes\n", err, target)
	}
}
