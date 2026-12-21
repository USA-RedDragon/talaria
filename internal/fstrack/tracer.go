package fstrack

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// retryDial is how long a Tracer waits after a failed dial before it
// tries the service again; each command in between runs untraced.
const retryDial = 30 * time.Second

// Tracer is the daemon's side: it registers each command's cgroup with the
// service and ends the watch when the command ends. Without the service
// every call fails fast with ErrUnavailable, and commands run untraced.
type Tracer struct {
	// Socket is the service's socket.
	Socket string
	// Version is this talaria's version, for a note when the service's
	// differs.
	Version string
	// Dial connects; Dial (the package function) by default.
	Dial func(ctx context.Context, socket string) (*Client, error)

	mu       sync.Mutex
	c        *Client
	failedAt time.Time
	noted    bool
}

func (t *Tracer) client(ctx context.Context) (*Client, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.c != nil {
		return t.c, nil
	}
	if !t.failedAt.IsZero() && time.Since(t.failedAt) < retryDial {
		return nil, fmt.Errorf("%w: the service did not answer", ErrUnavailable)
	}
	dial := t.Dial
	if dial == nil {
		dial = Dial
	}
	dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	c, err := dial(dctx, t.Socket)
	if err != nil {
		t.failedAt = time.Now()
		return nil, fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	t.failedAt = time.Time{}
	if !t.noted {
		t.noted = true
		slog.Info("File tracking service connected", "mode", c.Mode(), "service", c.ServerVersion(), "reason", c.Reason())
		if t.Version != "" && c.ServerVersion() != "" && c.ServerVersion() != t.Version {
			slog.Info("The file tracking service runs another release; talaria update updates it", "service", c.ServerVersion(), "talaria", t.Version)
		}
	}
	t.c = c
	return c, nil
}

// drop forgets c after a connection error, so the next call dials again.
func (t *Tracer) drop(c *Client) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.c == c {
		_ = c.Close()
		t.c = nil
	}
}

// do runs f on the service's client, once more on a new connection when
// the first fails with a connection error.
func (t *Tracer) do(ctx context.Context, f func(*Client) error) error {
	for attempt := 0; ; attempt++ {
		c, err := t.client(ctx)
		if err != nil {
			return err
		}
		if c.Mode() == ModeUnavailable {
			return fmt.Errorf("%w: %s", ErrUnavailable, c.Reason())
		}
		err = f(c)
		if err == nil || errors.Is(err, ErrRefused) || errors.Is(err, ErrUnavailable) || attempt > 0 {
			return err
		}
		t.drop(c)
	}
}

// Watch registers the cgroup at path (as in /proc/<pid>/cgroup) and
// returns the watch's id.
func (t *Tracer) Watch(ctx context.Context, cgroup string) (string, error) {
	var id string
	err := t.do(ctx, func(c *Client) error {
		var err error
		id, err = c.Watch(ctx, cgroup)
		return err
	})
	return id, err
}

// Adopted lists the cgroups the watch id's command started outside its
// own (Client.Adopted).
func (t *Tracer) Adopted(ctx context.Context, id string) ([]Unit, error) {
	var u []Unit
	err := t.do(ctx, func(c *Client) error {
		var err error
		u, err = c.Adopted(ctx, id)
		return err
	})
	return u, err
}

// Finish ends the watch id and returns its report, with the service's
// mode in it.
func (t *Tracer) Finish(ctx context.Context, id string) (*Report, error) {
	return t.finish(ctx, id, false)
}

func (t *Tracer) FinishRetained(ctx context.Context, id string) (*Report, error) {
	return t.finish(ctx, id, true)
}

func (t *Tracer) finish(ctx context.Context, id string, retain bool) (*Report, error) {
	var r *Report
	mode := ModeLSM
	err := t.do(ctx, func(c *Client) error {
		mode = c.Mode()
		var err error
		r, err = c.unwatch(ctx, id, retain)
		if r != nil {
			r.Mode = c.Mode()
		}
		return err
	})
	if errors.Is(err, ErrNoWatch) {
		return &Report{Mode: mode, Incomplete: true,
			Notes: []string{"the file tracking service no longer holds this watch or its report"}}, nil
	}
	return r, err
}
