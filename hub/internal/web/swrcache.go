package web

import (
	"context"
	"strings"
	"sync"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

const (
	// swrReadLimit bounds one read, which runs apart from the asker's
	// request so one asker leaving never wastes it.
	swrReadLimit = 25 * time.Second
	// swrMax caps the entries of one cache.
	swrMax = 512
)

// swrCache keeps the last good answer of a slow read, by user and key,
// and serves it at once: stale-while-revalidate. An answer younger than
// fresh is served as is. An older one is served too while one read, in the
// background, replaces it; past expire it is not served. An ask with no
// answer waits for the read, and askers at the same time share it. A read
// that fails keeps nothing and leaves the old answer; the next ask tries
// again. A change calls invalidate, which drops the user's answers, and
// the answer of a read begun before it is not kept.
type swrCache[T any] struct {
	fresh, expire time.Duration
	now           func() time.Time

	mu sync.Mutex
	m  map[string]*swrEntry[T]
}

type swrEntry[T any] struct {
	v    T
	at   time.Time
	has  bool
	gen  int
	call *swrCall[T]
}

type swrCall[T any] struct {
	done chan struct{}
	v    T
	err  error
}

func newSWRCache[T any](fresh, expire time.Duration) *swrCache[T] {
	return &swrCache[T]{fresh: fresh, expire: expire, now: time.Now}
}

func swrKey(user, key string) string { return user + "\x00" + key }

// get answers user's key: from the kept answer when there is one, else
// from read. read says with its bool whether the answer may be kept (a
// partial one may not).
func (c *swrCache[T]) get(ctx context.Context, user, key string, read func(context.Context) (T, bool, error)) (T, error) {
	k := swrKey(user, key)
	c.mu.Lock()
	if c.m == nil {
		c.m = map[string]*swrEntry[T]{}
	}
	e := c.m[k]
	if e == nil {
		if len(c.m) >= swrMax {
			for ek, x := range c.m {
				if x.call == nil {
					delete(c.m, ek)
				}
			}
		}
		e = &swrEntry[T]{}
		c.m[k] = e
	}
	if e.has {
		age := c.now().Sub(e.at)
		if age <= c.expire {
			v := e.v
			if age > c.fresh && e.call == nil {
				c.start(ctx, k, e, read)
			}
			c.mu.Unlock()
			return v, nil
		}
		e.has = false
	}
	call := e.call
	if call == nil {
		call = c.start(ctx, k, e, read)
	}
	c.mu.Unlock()
	select {
	case <-call.done:
		return call.v, call.err
	case <-ctx.Done():
		var zero T
		return zero, ctx.Err()
	}
}

// start begins the read of e. c.mu is held.
func (c *swrCache[T]) start(ctx context.Context, k string, e *swrEntry[T], read func(context.Context) (T, bool, error)) *swrCall[T] {
	call := &swrCall[T]{done: make(chan struct{})}
	e.call = call
	gen := e.gen
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), swrReadLimit)
	go func() {
		defer cancel()
		v, keep, err := read(rctx)
		call.v, call.err = v, err
		c.mu.Lock()
		if e.call == call {
			e.call = nil
		}
		if err == nil && keep && e.gen == gen {
			e.v, e.at, e.has = v, c.now(), true
		}
		if !e.has && e.call == nil && c.m[k] == e {
			delete(c.m, k)
		}
		c.mu.Unlock()
		close(call.done)
	}()
	return call
}

// invalidate drops every answer kept for user, after a change that the
// next read must show.
func (c *swrCache[T]) invalidate(user string) {
	prefix := user + "\x00"
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, e := range c.m {
		if strings.HasPrefix(k, prefix) {
			e.has, e.call = false, nil
			e.gen++
			if c.m[k] == e {
				delete(c.m, k)
			}
		}
	}
}

const (
	// swrFresh is how long a kept list is served with no new read; leftovers
	// change a little sooner than the rest.
	swrFresh          = 30 * time.Second
	swrFreshLeftovers = 20 * time.Second
	// swrExpire is how long a kept list may stand in for a slow read.
	swrExpire = 10 * time.Minute
	// swrPanelExpire is the same for the chat panel's tools and safety.
	swrPanelExpire = time.Hour
)

// swrCaches are the hub's kept answers of the lists that rarely change but
// are slow to read: each is read again in the background and dropped by a
// change made through the hub (see invalidateFor).
type swrCaches struct {
	leftovers   *swrCache[hub.LeftoverReport]
	claudeAccts *swrCache[hub.ClaudeAccounts]
	claudePool  *swrCache[hub.ClaudePool]
	jobs        *swrCache[hub.Jobs]
	runChats    *swrCache[hub.Jobs]
	memory      *swrCache[[]hub.MemoryBackend]
	devices     *swrCache[[]deviceJSON]
	// agentSummary and yolo are the chat's Tools, skills and safety panel:
	// five reads of the agent and one of the chat, any of which waits
	// behind a busy agent.
	agentSummary *swrCache[map[string]any]
	yolo         *swrCache[bool]
}

func newSWRCaches() swrCaches {
	return swrCaches{
		leftovers:   newSWRCache[hub.LeftoverReport](swrFreshLeftovers, swrExpire),
		claudeAccts: newSWRCache[hub.ClaudeAccounts](swrFresh, swrExpire),
		claudePool:  newSWRCache[hub.ClaudePool](swrFresh, swrExpire),
		jobs:        newSWRCache[hub.Jobs](swrFresh, swrExpire),
		runChats:    newSWRCache[hub.Jobs](swrFresh, swrExpire),
		memory:      newSWRCache[[]hub.MemoryBackend](swrFresh, swrExpire),
		devices:     newSWRCache[[]deviceJSON](swrFresh, swrExpire),
		// Every change made through the hub drops them, so they may stand
		// long; the panel reads them again each time it opens.
		agentSummary: newSWRCache[map[string]any](swrFresh, swrPanelExpire),
		yolo:         newSWRCache[bool](swrFresh, swrPanelExpire),
	}
}

// invalidateFor drops the kept lists a change at path (a non-GET request)
// can make out of date, for user.
func (c *swrCaches) invalidateFor(user, path string) {
	has := func(prefix string) bool { return path == prefix || strings.HasPrefix(path, prefix+"/") }
	switch {
	case has("/api/leftovers"):
		c.leftovers.invalidate(user)
	case has("/api/claude"):
		c.claudeAccts.invalidate(user)
		c.claudePool.invalidate(user)
	case has("/api/scheduled"):
		c.jobs.invalidate(user)
		c.runChats.invalidate(user)
	case has("/api/memory"):
		c.memory.invalidate(user)
	case has("/api/devices"):
		c.devices.invalidate(user)
	case has("/api/agent"):
		c.agentSummary.invalidate(user)
	case strings.HasPrefix(path, "/api/sessions/") && strings.HasSuffix(path, "/yolo"):
		c.yolo.invalidate(user)
	}
}
