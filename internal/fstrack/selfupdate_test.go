package fstrack_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/fstrack"
)

func replaceBin(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path+".new", []byte("v2"), 0o755); err != nil { //nolint:gosec // a test program
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
}

func fakeBin(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "talaria-fstrack")
	if err := os.WriteFile(p, []byte("v1"), 0o755); err != nil { //nolint:gosec // a test program
		t.Fatal(err)
	}
	return p
}

func TestWatchBinaryReturnsOnceTheBinaryIsReplacedAndNoWatchRuns(t *testing.T) {
	t.Parallel()
	p := fakeBin(t)
	w := &fstrack.BinaryWatch{Path: p, Poll: 5 * time.Millisecond, MaxWait: time.Minute, Active: func() int { return 0 }}
	done := make(chan error, 1)
	go func() { done <- w.Wait(context.Background()) }()
	select {
	case err := <-done:
		t.Fatalf("returned before the binary changed: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	time.Sleep(30 * time.Millisecond)
	replaceBin(t, p)
	select {
	case err := <-done:
		if !errors.Is(err, fstrack.ErrBinaryReplaced) {
			t.Fatalf("got %v, want ErrBinaryReplaced", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("did not notice the replaced binary")
	}
}

func TestWatchBinaryWaitsForRunningWatchesThenGivesUpAtMaxWait(t *testing.T) {
	t.Parallel()
	p := fakeBin(t)
	var active atomic.Int32
	active.Store(2)
	w := &fstrack.BinaryWatch{Path: p, Poll: 5 * time.Millisecond, MaxWait: 300 * time.Millisecond, Active: func() int { return int(active.Load()) }}
	done := make(chan error, 1)
	start := time.Now()
	go func() { done <- w.Wait(context.Background()) }()
	time.Sleep(30 * time.Millisecond)
	replaceBin(t, p)
	select {
	case err := <-done:
		t.Fatalf("restarted with watches in flight before MaxWait: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	active.Store(0)
	select {
	case err := <-done:
		if !errors.Is(err, fstrack.ErrBinaryReplaced) || time.Since(start) > 250*time.Millisecond {
			t.Fatalf("err %v after %v", err, time.Since(start))
		}
	case <-time.After(time.Second):
		t.Fatal("did not return once the watches ended")
	}
}

func TestWatchBinaryRestartsAtMaxWaitEvenWithWatches(t *testing.T) {
	t.Parallel()
	p := fakeBin(t)
	w := &fstrack.BinaryWatch{Path: p, Poll: 5 * time.Millisecond, MaxWait: 80 * time.Millisecond, Active: func() int { return 3 }}
	done := make(chan error, 1)
	go func() { done <- w.Wait(context.Background()) }()
	time.Sleep(30 * time.Millisecond)
	replaceBin(t, p)
	select {
	case err := <-done:
		if !errors.Is(err, fstrack.ErrBinaryReplaced) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("never gave up waiting")
	}
}

func TestWatchBinaryStopsWithItsContext(t *testing.T) {
	t.Parallel()
	w := &fstrack.BinaryWatch{Path: fakeBin(t), Poll: 5 * time.Millisecond}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := w.Wait(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestWatchBinaryIgnoresAMissingBinary(t *testing.T) {
	t.Parallel()
	p := fakeBin(t)
	w := &fstrack.BinaryWatch{Path: p, Poll: 5 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	go func() { _ = os.Remove(p) }()
	if err := w.Wait(ctx); errors.Is(err, fstrack.ErrBinaryReplaced) {
		t.Fatal("a missing binary (an uninstall) must not restart the service")
	}
}
