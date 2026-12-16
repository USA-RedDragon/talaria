package fstrack

import (
	"context"
	"errors"
	"os"
	"time"
)

// ErrBinaryReplaced is returned by BinaryWatch.Wait when the service's own
// binary was replaced on disk. The service exits with it, and systemd
// (Restart=on-failure) starts the new binary, so an update takes effect
// without anyone running systemctl.
var ErrBinaryReplaced = errors.New("the service's binary was replaced")

// BinaryWatch notices that the running binary was replaced, as talaria
// fstrack install does with a rename of a new file over it (a new inode).
type BinaryWatch struct {
	// Path is the binary the service runs from.
	Path string
	// Poll is how often to look; 10s by default.
	Poll time.Duration
	// MaxWait is how long to wait for Active to reach 0 after the
	// replacement before restarting anyway; 30m by default. A restart
	// loses the watches of running commands (the server keeps them in
	// memory), whose clients then read nothing for the files they made.
	MaxWait time.Duration
	// Active returns how many watches run; nil means none.
	Active func() int
	// OnWait is called once when the binary was replaced but watches
	// still run.
	OnWait func(active int)
}

// Wait blocks until the binary was replaced and no watch runs (or MaxWait
// passed) and returns ErrBinaryReplaced, or until ctx ends. A binary that
// went missing (an uninstall) is not a replacement.
func (w *BinaryWatch) Wait(ctx context.Context) error {
	poll, maxWait := w.Poll, w.MaxWait
	if poll <= 0 {
		poll = 10 * time.Second
	}
	if maxWait <= 0 {
		maxWait = 30 * time.Minute
	}
	orig, err := statBinary(w.Path)
	if err != nil {
		<-ctx.Done()
		return ctx.Err()
	}
	var since time.Time
	warned := false
	t := time.NewTicker(poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
		cur, err := statBinary(w.Path)
		if err != nil || os.SameFile(orig, cur) {
			continue
		}
		if since.IsZero() {
			since = time.Now()
		}
		n := 0
		if w.Active != nil {
			n = w.Active()
		}
		if n == 0 || time.Since(since) >= maxWait {
			return ErrBinaryReplaced
		}
		if !warned && w.OnWait != nil {
			warned = true
			w.OnWait(n)
		}
	}
}
