package service

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// A Hermes that lists gateway.CapSessionsChangedIDs tells every client which chats
// moved and which run (sessions.changed). The hub then keeps each backend's chat list
// from those words instead of reading it every few seconds: a chat it does not know
// is read by id, a known one is marked active, the running set marks chats running,
// and the whole list is read again only every Options.ListResync while pages ask for
// it (and when Hermes could not say what moved). Pages hear of each change at once
// through WatchList.

// Defaults of Options.ListResync, and how long a pushed list is served.
const (
	defaultListResync = 2 * time.Minute
	pushServeFor      = 10 * time.Minute
	// pushLookupGap is how long the hub gathers the chats Hermes names before it
	// reads them, and pushMissFor how long a chat that no read found is not read again
	// (a subagent's or an internal session the picker never offers).
	pushLookupGap = 300 * time.Millisecond
	pushMissFor   = 10 * time.Minute
	// pushOlderFor is how long the lookup of older pinned chats is reused while Hermes
	// pushes: a change to one of them is pushed and read by id.
	pushOlderFor = 10 * time.Minute
)

// pushState is what the pushes of a backend's Hermes said, guarded by its mu.
type pushState struct {
	mu sync.Mutex
	// on is the connection whose Hermes pushes; nil while none does (or it is not
	// known yet).
	on *gateway.Client
	// running is the chats Hermes said run, valid while known.
	running map[string]bool
	known   bool
	// activeAt is when each chat last moved, as the pushes said.
	activeAt map[string]time.Time
	// readRun are the chats the last whole read listed running, at readAt: a chat
	// whose only work runs in the background is running there and not in the pushed
	// set; it stays running until a push names it after the read.
	readRun map[string]bool
	readAt  time.Time
	// missing are the chats no read by id found, until when.
	missing map[string]time.Time
	// asking are the chats to read by id, and armed that a read waits.
	asking map[string]bool
	armed  bool
}

// ListPushed reports whether the backend's Hermes pushes chat list changes on the
// hub's connection to it now.
func (s *Service) ListPushed(backendID string) bool {
	b := s.backends[backendID]
	return b != nil && b.pushing()
}

// WatchList returns a channel that gets a value after any backend's chat list may have
// changed, until ctx ends. A slow reader misses none: one value stands for all since.
func (s *Service) WatchList(ctx context.Context) <-chan struct{} {
	ch := make(chan struct{}, 1)
	s.listWatchMu.Lock()
	if s.listWatchers == nil {
		s.listWatchers = map[chan struct{}]bool{}
	}
	s.listWatchers[ch] = true
	s.listWatchMu.Unlock()
	go func() {
		<-ctx.Done()
		s.listWatchMu.Lock()
		delete(s.listWatchers, ch)
		s.listWatchMu.Unlock()
	}()
	return ch
}

// listChanged wakes every WatchList.
func (s *Service) listChanged() {
	s.listWatchMu.Lock()
	defer s.listWatchMu.Unlock()
	for ch := range s.listWatchers {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// pushing reports whether the hub's current connection pushes list changes.
func (b *backend) pushing() bool {
	b.mu.Lock()
	c := b.client
	b.mu.Unlock()
	b.push.mu.Lock()
	defer b.push.mu.Unlock()
	return c != nil && b.push.on == c && alive(c)
}

// checkPush asks a new connection whether its Hermes pushes list changes.
//
//nolint:contextcheck // runs beside the dial that made c, for the connection's life
func (b *backend) checkPush(c *gateway.Client) {
	// Whatever an earlier connection (the gateway before a handover or a
	// reconnect) said about running chats is stale from now: the list is
	// read again, or this Hermes pushes the set.
	b.forgetPushed()
	ctx, cancel := context.WithTimeout(b.svc.ctx, b.svc.opts.CallTimeout)
	defer cancel()
	if !b.capable(ctx, c, gateway.CapSessionsChangedIDs) {
		return
	}
	b.push.mu.Lock()
	b.push.on = c
	b.push.mu.Unlock()
	b.svc.listChanged()
}

// turnEnded clears a chat's running flag at the end of its turn, from whichever
// gateway streamed it: a later push or read says the chat runs again if it does.
func (b *backend) turnEnded(id string) {
	b.push.mu.Lock()
	delete(b.push.running, id)
	delete(b.push.readRun, id)
	if b.push.activeAt == nil {
		b.push.activeAt = map[string]time.Time{}
	}
	b.push.activeAt[id] = time.Now()
	b.push.mu.Unlock()
	// The list the hub holds says it runs until the next read: it does not.
	b.listMu.Lock()
	for i := range b.listed {
		if b.listed[i].ID == id {
			b.listed[i].Running = false
		}
	}
	b.listMu.Unlock()
}

// forgetPushed drops what the pushes and reads of an earlier connection said
// run: the running set is known again from the next push or read.
func (b *backend) forgetPushed() {
	b.push.mu.Lock()
	b.push.on = nil
	b.push.known = false
	b.push.running = nil
	b.push.readRun = nil
	b.push.mu.Unlock()
}

// sessionsChanged takes a sessions.changed from c.
func (b *backend) sessionsChanged(c *gateway.Client, raw json.RawMessage) {
	b.push.mu.Lock()
	on := b.push.on == c && c != nil
	b.push.mu.Unlock()
	if !on {
		// A Hermes that does not say what moved: the hub reads the list as before.
		return
	}
	var p gateway.SessionsChanged
	if json.Unmarshal(raw, &p) != nil {
		p = gateway.SessionsChanged{}
	}
	now := time.Now()
	if p.Running != nil {
		b.setRunning(*p.Running, now)
	}
	if p.SessionIDs == nil || p.Running == nil {
		// Hermes cannot say which chats moved, or which run: read the whole list again.
		b.touchList()
		b.refreshList(b.svc.ctx)
	} else {
		b.named(*p.SessionIDs, now)
	}
	b.svc.listChanged()
}

// setRunning takes the chats Hermes says run now.
func (b *backend) setRunning(ids []string, now time.Time) {
	b.push.mu.Lock()
	was := b.push.running
	b.push.running = make(map[string]bool, len(ids))
	if b.push.activeAt == nil {
		b.push.activeAt = map[string]time.Time{}
	}
	started := false
	for _, id := range ids {
		b.push.running[id] = true
		if !was[id] {
			b.push.activeAt[id] = now
			started = true
		}
	}
	for id := range was {
		if !b.push.running[id] {
			b.push.activeAt[id] = now
		}
	}
	b.push.known = true
	b.push.mu.Unlock()
	if started {
		b.svc.kickWatch()
	}
}

// named takes the chats Hermes says moved: a known one is marked active, an unknown
// one is read by id.
func (b *backend) named(ids []string, now time.Time) {
	b.listMu.Lock()
	known := make(map[string]bool, len(b.listed))
	for _, x := range b.listed {
		known[x.ID] = true
	}
	b.listMu.Unlock()
	b.olderMu.Lock()
	older := map[string]bool{}
	for id := range b.olderFound {
		older[id] = true
	}
	b.olderMu.Unlock()
	b.push.mu.Lock()
	defer b.push.mu.Unlock()
	if b.push.activeAt == nil {
		b.push.activeAt = map[string]time.Time{}
	}
	for _, id := range ids {
		switch {
		case hub.IsBackground(id):
		case known[id]:
			b.push.activeAt[id] = now
		case older[id]:
			// A pinned chat past the newest page moved: it is read again by id.
			b.push.activeAt[id] = now
			b.askLocked(id)
		case now.Before(b.push.missing[id]):
		default:
			b.askLocked(id)
		}
	}
}

// askLocked adds id to the chats read by id soon. push.mu is held.
func (b *backend) askLocked(id string) {
	if b.push.asking == nil {
		b.push.asking = map[string]bool{}
	}
	b.push.asking[id] = true
	if b.push.armed {
		return
	}
	b.push.armed = true
	time.AfterFunc(pushLookupGap, b.lookupAsked)
}

// lookupAsked reads the chats named since the last read: by id among the stored
// chats, then in the live list for those the stored picker does not offer (an open
// chat). Each found chat joins the kept list; one neither read found is left alone
// for pushMissFor.
//
//nolint:contextcheck // runs on a timer, for the service's life
func (b *backend) lookupAsked() {
	b.push.mu.Lock()
	ids := make([]string, 0, len(b.push.asking))
	for id := range b.push.asking {
		ids = append(ids, id)
	}
	b.push.asking, b.push.armed = nil, false
	b.push.mu.Unlock()
	if len(ids) == 0 || b.isClosed() {
		return
	}
	slices.Sort(ids)
	ctx := b.svc.ctx
	var lists []gateway.ListParams
	for chunk := range slices.Chunk(ids, gateway.MaxSessionIDs) {
		lists = append(lists, gateway.ListParams{Scope: gateway.ScopeStored, Limit: len(chunk), Picker: true, SessionIDs: chunk})
	}
	found, err := b.listRows(ctx, lists, false)
	if err != nil {
		b.log.Debug("read named chats", "error", err.Error())
		b.retryAsk(ids)
		return
	}
	got := map[string]hub.Session{}
	for _, x := range found {
		if slices.Contains(ids, x.ID) {
			got[x.ID] = x
		}
	}
	if len(got) < len(ids) {
		live, err := b.listRows(ctx, []gateway.ListParams{{Scope: gateway.ScopeLive, Limit: listPage, IncludeHidden: true, Picker: true}}, false)
		if err != nil {
			b.log.Debug("read named live chats", "error", err.Error())
		}
		for _, x := range live {
			if _, have := got[x.ID]; !have && slices.Contains(ids, x.ID) {
				got[x.ID] = x
			}
		}
	}
	b.mergeNamed(ids, got)
	b.svc.listChanged()
}

// retryAsk asks for ids again after a failed read.
func (b *backend) retryAsk(ids []string) {
	b.push.mu.Lock()
	defer b.push.mu.Unlock()
	for _, id := range ids {
		b.askLocked(id)
	}
}

// mergeNamed puts the chats a read by id found into the kept list and the older
// chats it holds, and notes the asked ones it did not find.
func (b *backend) mergeNamed(ids []string, got map[string]hub.Session) {
	now := time.Now()
	b.listMu.Lock()
	if b.listed != nil {
		for i, x := range b.listed {
			if y, ok := got[x.ID]; ok {
				// A read by id has no activity counts: the kept ones stay.
				y.Activity = x.Activity
				b.listed[i] = y
			}
		}
		for _, id := range ids {
			if y, ok := got[id]; ok && !slices.ContainsFunc(b.listed, func(x hub.Session) bool { return x.ID == id }) {
				b.listed = append(b.listed, y)
			}
		}
	}
	b.listMu.Unlock()
	b.olderMu.Lock()
	for id, y := range got {
		if x, ok := b.olderFound[id]; ok {
			y.Activity = x.Activity
			b.olderFound[id] = y
		}
	}
	b.olderMu.Unlock()
	b.push.mu.Lock()
	defer b.push.mu.Unlock()
	if b.push.missing == nil {
		b.push.missing = map[string]time.Time{}
	}
	for _, id := range ids {
		if _, ok := got[id]; ok {
			delete(b.push.missing, id)
		} else {
			b.push.missing[id] = now.Add(pushMissFor)
		}
	}
	for id, t := range b.push.missing {
		if now.After(t) {
			delete(b.push.missing, id)
		}
	}
}

// overlay puts what the pushes and the hub's subscriptions say on a list of the
// backend's chats: whether each runs (pushed), when it last moved, its title as the
// chat's own events gave it, and what it waits for.
func (b *backend) overlay(list []hub.Session) []hub.Session {
	b.push.mu.Lock()
	pushed := b.push.known && b.push.on != nil
	var active map[string]time.Time
	if pushed {
		active = b.push.activeAt
	}
	for i := range list {
		x := &list[i]
		if pushed {
			x.Running = b.runsLocked(x.ID)
			if t := active[x.ID]; t.After(x.UpdatedAt) {
				x.UpdatedAt = t
			}
		}
	}
	b.push.mu.Unlock()
	for i := range list {
		x := &list[i]
		if t := b.liveTitle(x.ID); t != "" {
			x.Title = t
		}
		// A chat waits for the user while its turn, or a subagent's, holds a prompt.
		x.Needs, x.Waiting = b.needs(x.ID)
	}
	return list
}

// liveTitle is the title the hub's subscription to a chat last heard, "" for none.
func (b *backend) liveTitle(id string) string {
	b.mu.Lock()
	ls := b.sessions[id]
	b.mu.Unlock()
	if ls == nil {
		return ""
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.retired {
		return ""
	}
	return ls.title
}

// pushedRunning is the chats Hermes last said run, and whether it said.
func (b *backend) pushedRunning() (map[string]bool, bool) {
	if !b.pushing() {
		return nil, false
	}
	b.push.mu.Lock()
	defer b.push.mu.Unlock()
	if !b.push.known {
		return nil, false
	}
	out := make(map[string]bool, len(b.push.running))
	for id := range b.push.running {
		out[id] = true
	}
	for id := range b.push.readRun {
		if b.runsLocked(id) {
			out[id] = true
		}
	}
	return out, true
}

// runsLocked is whether a chat runs: Hermes pushed it running, or the last whole read
// listed it running and no push named it since. push.mu is held.
func (b *backend) runsLocked(id string) bool {
	if b.push.running[id] {
		return true
	}
	return b.push.readRun[id] && !b.push.activeAt[id].After(b.push.readAt)
}

// readRunning notes the running chats of a whole read of a pushing Hermes, begun at
// from.
func (b *backend) readRunning(list []hub.Session, from time.Time) {
	if !b.pushing() {
		return
	}
	run := map[string]bool{}
	for _, x := range list {
		if x.Running {
			run[x.ID] = true
		}
	}
	b.push.mu.Lock()
	b.push.readRun, b.push.readAt = run, from
	if !b.push.known {
		b.push.running, b.push.known = map[string]bool{}, true
	}
	b.push.mu.Unlock()
}
