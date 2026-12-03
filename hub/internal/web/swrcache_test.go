package web

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// swrClock is a clock the test moves.
type swrClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *swrClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *swrClock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newTestSWR(fresh, expire time.Duration) (*swrCache[int], *swrClock) {
	clk := &swrClock{t: time.Unix(1000, 0)}
	c := newSWRCache[int](fresh, expire)
	c.now = clk.now
	return c, clk
}

// counter is a reader that counts its calls and answers its n.
type counter struct {
	calls atomic.Int32
	val   atomic.Int32
}

func (r *counter) read(context.Context) (int, bool, error) {
	r.calls.Add(1)
	return int(r.val.Load()), true, nil
}

func waitCalls(t *testing.T, r *counter, want int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for r.calls.Load() < want {
		if time.Now().After(deadline) {
			t.Fatalf("reads = %d, want %d", r.calls.Load(), want)
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSWRFreshHitDoesNotRead(t *testing.T) {
	t.Parallel()
	c, clk := newTestSWR(30*time.Second, 10*time.Minute)
	r := &counter{}
	r.val.Store(1)
	ctx := context.Background()
	if v, err := c.get(ctx, "alice", "k", r.read); err != nil || v != 1 {
		t.Fatalf("first = %d %v", v, err)
	}
	clk.add(29 * time.Second)
	r.val.Store(2)
	if v, err := c.get(ctx, "alice", "k", r.read); err != nil || v != 1 || r.calls.Load() != 1 {
		t.Fatalf("fresh = %d %v reads=%d", v, err, r.calls.Load())
	}
}

func TestSWRStaleServedAndRefreshedOnce(t *testing.T) {
	t.Parallel()
	c, clk := newTestSWR(30*time.Second, 10*time.Minute)
	r := &counter{}
	r.val.Store(1)
	ctx := context.Background()
	if _, err := c.get(ctx, "alice", "k", r.read); err != nil {
		t.Fatal(err)
	}
	clk.add(time.Minute)
	release := make(chan struct{})
	var slow atomic.Int32
	read := func(context.Context) (int, bool, error) {
		slow.Add(1)
		<-release
		return 2, true, nil
	}
	for range 5 {
		if v, err := c.get(ctx, "alice", "k", read); err != nil || v != 1 {
			t.Fatalf("stale = %d %v", v, err)
		}
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for {
		v, _ := c.get(ctx, "alice", "k", read)
		if v == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("refresh never landed")
		}
		time.Sleep(time.Millisecond)
	}
	if n := slow.Load(); n != 1 {
		t.Fatalf("background reads = %d, want 1", n)
	}
}

func TestSWRConcurrentFirstAskersShareOneRead(t *testing.T) {
	t.Parallel()
	c, _ := newTestSWR(time.Second, time.Minute)
	release := make(chan struct{})
	var reads atomic.Int32
	read := func(context.Context) (int, bool, error) {
		reads.Add(1)
		<-release
		return 7, true, nil
	}
	var wg sync.WaitGroup
	got := make([]int, 8)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], _ = c.get(context.Background(), "alice", "k", read)
		}()
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	for _, v := range got {
		if v != 7 {
			t.Fatalf("got = %v", got)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Fatalf("reads = %d, want 1", n)
	}
}

func TestSWRAskerLeavesWhenItsContextEnds(t *testing.T) {
	t.Parallel()
	c, _ := newTestSWR(time.Second, time.Minute)
	release := make(chan struct{})
	defer close(release)
	read := func(context.Context) (int, bool, error) { <-release; return 1, true, nil }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := c.get(ctx, "alice", "k", read); done <- err }()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("asker still waits")
	}
}

func TestSWRInvalidateDropsEntry(t *testing.T) {
	t.Parallel()
	c, _ := newTestSWR(30*time.Second, 10*time.Minute)
	r := &counter{}
	r.val.Store(1)
	ctx := context.Background()
	_, _ = c.get(ctx, "alice", "k", r.read)
	r.val.Store(2)
	c.invalidate("alice")
	if v, _ := c.get(ctx, "alice", "k", r.read); v != 2 || r.calls.Load() != 2 {
		t.Fatalf("after write = %d reads=%d", v, r.calls.Load())
	}
}

func TestSWRInvalidateDuringReadDiscardsOldResult(t *testing.T) {
	t.Parallel()
	c, _ := newTestSWR(30*time.Second, 10*time.Minute)
	started, release := make(chan struct{}), make(chan struct{})
	old := func(context.Context) (int, bool, error) {
		close(started)
		<-release
		return 1, true, nil
	}
	done := make(chan struct{})
	go func() { _, _ = c.get(context.Background(), "alice", "k", old); close(done) }()
	<-started
	c.invalidate("alice")
	close(release)
	<-done
	r := &counter{}
	r.val.Store(2)
	if v, _ := c.get(context.Background(), "alice", "k", r.read); v != 2 {
		t.Fatalf("a read begun before the write was kept: %d", v)
	}
}

func TestSWRErrorsAreNotCached(t *testing.T) {
	t.Parallel()
	c, clk := newTestSWR(30*time.Second, 10*time.Minute)
	boom := errors.New("boom")
	var fail atomic.Bool
	fail.Store(true)
	var reads atomic.Int32
	read := func(context.Context) (int, bool, error) {
		reads.Add(1)
		if fail.Load() {
			return 0, true, boom
		}
		return 5, true, nil
	}
	ctx := context.Background()
	if _, err := c.get(ctx, "alice", "k", read); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	fail.Store(false)
	if v, err := c.get(ctx, "alice", "k", read); err != nil || v != 5 {
		t.Fatalf("after error = %d %v", v, err)
	}
	// A failed refresh keeps the old entry; the next ask tries again.
	fail.Store(true)
	clk.add(time.Minute)
	if v, err := c.get(ctx, "alice", "k", read); err != nil || v != 5 {
		t.Fatalf("stale on failing refresh = %d %v", v, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for reads.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatal("no refresh")
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)
	fail.Store(false)
	_, _ = c.get(ctx, "alice", "k", read)
	deadline = time.Now().Add(5 * time.Second)
	for reads.Load() < 4 {
		if time.Now().After(deadline) {
			t.Fatalf("the next ask did not try again, reads = %d", reads.Load())
		}
		time.Sleep(time.Millisecond)
	}
}

func TestSWRPartialAnswersAreNotKept(t *testing.T) {
	t.Parallel()
	c, _ := newTestSWR(30*time.Second, 10*time.Minute)
	var reads atomic.Int32
	read := func(context.Context) (int, bool, error) { reads.Add(1); return 3, false, nil }
	for range 2 {
		if v, err := c.get(context.Background(), "alice", "k", read); err != nil || v != 3 {
			t.Fatalf("partial = %d %v", v, err)
		}
	}
	if reads.Load() != 2 {
		t.Fatalf("reads = %d, want 2", reads.Load())
	}
}

func TestSWRExpiredEntryIsNotServed(t *testing.T) {
	t.Parallel()
	c, clk := newTestSWR(30*time.Second, 10*time.Minute)
	r := &counter{}
	r.val.Store(1)
	ctx := context.Background()
	_, _ = c.get(ctx, "alice", "k", r.read)
	clk.add(11 * time.Minute)
	r.val.Store(2)
	if v, _ := c.get(ctx, "alice", "k", r.read); v != 2 {
		t.Fatalf("expired entry served: %d", v)
	}
}

func TestSWRUsersAndKeysAreSeparate(t *testing.T) {
	t.Parallel()
	c, _ := newTestSWR(30*time.Second, 10*time.Minute)
	ctx := context.Background()
	val := func(n int) func(context.Context) (int, bool, error) {
		return func(context.Context) (int, bool, error) { return n, true, nil }
	}
	_, _ = c.get(ctx, "alice", "k", val(1))
	if v, _ := c.get(ctx, "bob", "k", val(2)); v != 2 {
		t.Fatalf("bob got alice's entry: %d", v)
	}
	if v, _ := c.get(ctx, "alice", "k2", val(3)); v != 3 {
		t.Fatalf("other key shared: %d", v)
	}
	c.invalidate("bob")
	if v, _ := c.get(ctx, "alice", "k", val(9)); v != 1 {
		t.Fatalf("bob's write dropped alice's entry: %d", v)
	}
	// A user whose name prefixes another's is another user.
	_, _ = c.get(ctx, "al", "k", val(4))
	c.invalidate("al")
	if v, _ := c.get(ctx, "alice", "k", val(9)); v != 1 {
		t.Fatalf("al's write dropped alice's entry: %d", v)
	}
}
