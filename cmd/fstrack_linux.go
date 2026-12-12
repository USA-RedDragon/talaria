package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/USA-RedDragon/talaria/internal/config"
	"github.com/USA-RedDragon/talaria/internal/fstrack"
)

// fstrackServe runs the file tracking service until ctx ends. When the
// kernel programs cannot be loaded it still serves, and tells each client
// why tracking is unavailable.
func fstrackServe(ctx context.Context, cfg *config.Config, version string) error {
	if os.Geteuid() != 0 {
		return errors.New("the file tracking service must run as root; install it with talaria fstrack install")
	}
	mode := cfg.Fstrack.Mode
	if mode == "auto" {
		mode = ""
	}
	opts := fstrack.ServerOptions{Version: version}
	src, err := fstrack.Load(fstrack.LoadOptions{Mode: mode, RingSize: cfg.Fstrack.RingSizeMiB << 20})
	if err != nil {
		slog.Error("File tracking is unavailable on this kernel; clients fall back to the paths commands name", "error", err)
		opts.Unavailable = err.Error()
		src = nil
	} else {
		slog.Info("File tracking service started", "mode", src.Mode(), "version", version)
	}
	srv := fstrack.NewServer(src, opts)
	sock := cfg.Fstrack.Socket
	if err := os.MkdirAll(filepath.Dir(sock), 0o755); err != nil {
		return err
	}
	_ = os.Remove(sock)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		return err
	}
	// Anyone may connect; the service checks each peer's user.
	if err := os.Chmod(sock, 0o666); err != nil { //nolint:gosec // every user's daemon connects; SO_PEERCRED decides
		return err
	}
	go srv.Run(ctx)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if exe, err := os.Executable(); err == nil && strings.TrimSuffix(exe, " (deleted)") == fstrack.BinaryPath {
		go func() {
			w := &fstrack.BinaryWatch{Path: fstrack.BinaryPath, Active: srv.ActiveWatches, OnWait: func(n int) {
				slog.Info("The service's binary was replaced; restarting once its watches end", "watches", n)
			}}
			if err := w.Wait(ctx); errors.Is(err, fstrack.ErrBinaryReplaced) {
				cancel(err)
			}
		}()
	}
	if err := srv.Serve(ctx, ln); err != nil && ctx.Err() == nil {
		return fmt.Errorf("serve %s: %w", sock, err)
	}
	if errors.Is(context.Cause(ctx), fstrack.ErrBinaryReplaced) {
		slog.Info("Exiting so systemd starts the new binary")
		return fstrack.ErrBinaryReplaced
	}
	return nil
}
