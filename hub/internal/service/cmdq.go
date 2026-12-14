package service

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// A slash command that Hermes runs only between turns (/compress) is sent
// while a turn runs. The hub keeps it in its command queue (the store, so
// every replica and every page sees it, and a reload or a restart does not
// lose it) and runs it once, when the chat is idle again. Pages learn of it
// from the snapshot's pending list (hub.Pending.Command) and from the
// command.* events.

// memCommands is the command queue of a hub without a store: one replica's
// memory.
type memCommands struct {
	mu sync.Mutex
	q  map[hub.CommandRef][]hub.QueuedCommand
}

var _ hub.CommandQueue = (*memCommands)(nil)

func (m *memCommands) Commands(_ context.Context, backendID, sessionID string) ([]hub.QueuedCommand, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.q[hub.CommandRef{BackendID: backendID, SessionID: sessionID}]), nil
}

func (m *memCommands) AddCommand(_ context.Context, backendID, sessionID string, c hub.QueuedCommand) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := hub.CommandRef{BackendID: backendID, SessionID: sessionID}
	for _, x := range m.q[k] {
		if x.ID == c.ID {
			return false, nil
		}
	}
	if m.q == nil {
		m.q = map[hub.CommandRef][]hub.QueuedCommand{}
	}
	m.q[k] = append(m.q[k], c)
	slices.SortStableFunc(m.q[k], func(a, b hub.QueuedCommand) int { return a.At.Compare(b.At) })
	return true, nil
}

func (m *memCommands) TakeCommand(_ context.Context, backendID, sessionID, id string) (hub.QueuedCommand, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := hub.CommandRef{BackendID: backendID, SessionID: sessionID}
	for i, x := range m.q[k] {
		if id == "" || x.ID == id {
			m.q[k] = slices.Delete(m.q[k], i, i+1)
			if len(m.q[k]) == 0 {
				delete(m.q, k)
			}
			return x, true, nil
		}
	}
	return hub.QueuedCommand{}, false, nil
}

func (m *memCommands) CommandChats(context.Context) ([]hub.CommandRef, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]hub.CommandRef, 0, len(m.q))
	for k := range m.q {
		out = append(out, k)
	}
	return out, nil
}

// cmdEventTimeout bounds the store calls of the command queue.
const cmdEventTimeout = 10 * time.Second

// commandPending is how a snapshot lists a queued or running command.
func commandPending(c hub.QueuedCommand, running bool) hub.Pending {
	return hub.Pending{ID: c.ID, Status: hub.PendingQueued, Text: c.Text, SubmissionID: c.ID, Command: true, Running: running}
}

// deferred queues a command for the end of the chat's turn.
func (s *Service) deferred(ctx context.Context, b *backend, sessionID, id, text string) (hub.PromptResult, error) {
	ls, err := b.session(ctx, sessionID)
	if err != nil {
		if gateway.Retryable(err) {
			return hub.PromptResult{}, b.commandAway(err)
		}
		return hub.PromptResult{}, refusal(err)
	}
	defer ls.unpin()
	return s.deferCommand(ctx, b, ls, id, text)
}

// deferCommand queues a command until the chat's turn ends. A command sent
// again under the same ID is queued once.
func (s *Service) deferCommand(ctx context.Context, b *backend, ls *live, id, text string) (hub.PromptResult, error) {
	c := hub.QueuedCommand{ID: id, Text: text, At: time.Now()}
	added, err := s.cmds.AddCommand(ctx, b.cfg.ID, ls.id, c)
	if err != nil {
		return hub.PromptResult{}, refusal(err)
	}
	if added {
		b.cmdEvent(ls.id, hub.KindCommandQueued, hub.HeldInput{ID: id, Text: text})
	}
	// The turn may have ended while the command was being queued.
	ls.mu.Lock()
	ls.kickCommandsLocked()
	ls.mu.Unlock()
	return hub.PromptResult{ID: id, Deferred: true}, nil
}

// cmdEvent tells the viewers of every replica what became of a queued
// command, and keeps this replica's list for new snapshots.
func (b *backend) cmdEvent(sessionID, kind string, in hub.HeldInput) {
	b.holdMu.Lock()
	defer b.holdMu.Unlock()
	b.eventLocked(sessionID, kind, in)
}

// applyCommandEvent keeps ls.cmds, the commands a snapshot lists, as the
// events say. ls.mu is held.
func (ls *live) applyCommandEvent(kind string, in hub.HeldInput) {
	i := slices.IndexFunc(ls.cmds, func(p hub.Pending) bool { return p.ID == in.ID })
	switch kind {
	case hub.KindCommandQueued:
		p := commandPending(hub.QueuedCommand{ID: in.ID, Text: in.Text}, false)
		if i >= 0 {
			ls.cmds[i] = p
		} else {
			ls.cmds = append(ls.cmds, p)
		}
	case hub.KindCommandStarted:
		if i >= 0 {
			ls.cmds[i].Running = true
		} else {
			ls.cmds = append(ls.cmds, commandPending(hub.QueuedCommand{ID: in.ID, Text: in.Text}, true))
		}
	case hub.KindCommandDone, hub.KindCommandCancelled:
		if i >= 0 {
			ls.cmds = slices.Delete(ls.cmds, i, i+1)
		}
	}
}

// loadCommands makes ls.cmds the stored queue plus the commands that run
// now (they left the store when they started). ls.mu is not held.
func (b *backend) loadCommands(ctx context.Context, ls *live) []hub.Pending {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cmdEventTimeout)
	defer cancel()
	list, err := b.svc.cmds.Commands(cctx, b.cfg.ID, ls.id)
	if err != nil {
		b.log.Warn("read the command queue", "session", ls.id, "error", err.Error())
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	var out []hub.Pending
	for _, p := range ls.cmds {
		if p.Running {
			out = append(out, p)
		}
	}
	if err != nil {
		// Keep what this replica knew.
		for _, p := range ls.cmds {
			if !p.Running {
				out = append(out, p)
			}
		}
	}
	for _, c := range list {
		if !slices.ContainsFunc(out, func(p hub.Pending) bool { return p.ID == c.ID }) {
			out = append(out, commandPending(c, false))
		}
	}
	ls.cmds = out
	return slices.DeleteFunc(slices.Clone(out), func(p hub.Pending) bool { return isReview(p.ID) })
}

// withCommands is pending, a snapshot's list, with its commands replaced by
// cmds.
func withCommands(pending []json.RawMessage, cmds []hub.Pending) []json.RawMessage {
	out := make([]json.RawMessage, 0, len(pending)+len(cmds))
	for _, raw := range pending {
		var p struct {
			Command bool `json:"command"`
		}
		if json.Unmarshal(raw, &p) == nil && p.Command {
			continue
		}
		out = append(out, raw)
	}
	for _, c := range cmds {
		if isReview(c.ID) {
			// A leftovers review never shows in the chat.
			continue
		}
		if raw, err := json.Marshal(c); err == nil {
			out = append(out, raw)
		}
	}
	return out
}

// kickCommandsLocked starts the runner when the chat has queued commands.
// ls.mu is held.
func (ls *live) kickCommandsLocked() {
	if ls.cmdRun || ls.retired || !slices.ContainsFunc(ls.cmds, func(p hub.Pending) bool { return !p.Running }) {
		return
	}
	ls.cmdRun = true
	go ls.b.runCommands(ls.b.svc.ctx, ls)
}

// Between the end of a turn and the moment Hermes takes /compress, it may
// still say the chat runs: the runner asks again for this long.
const (
	cmdBusyWait  = 15 * time.Second
	cmdBusyRetry = 200 * time.Millisecond
)

// runCommands runs the chat's queued commands, oldest first, once the chat
// is idle. The store's TakeCommand hands each to one replica only.
func (b *backend) runCommands(ctx context.Context, ls *live) {
	defer func() {
		ls.mu.Lock()
		ls.cmdRun = false
		again := !ls.busyLocked() && slices.ContainsFunc(ls.cmds, func(p hub.Pending) bool { return !p.Running })
		ls.mu.Unlock()
		if again {
			ls.mu.Lock()
			ls.kickCommandsLocked()
			ls.mu.Unlock()
		}
	}()
	for {
		if ctx.Err() != nil || ls.busy() || b.heldCount(ls.id) > 0 {
			return
		}
		tctx, cancel := context.WithTimeout(ctx, cmdEventTimeout)
		c, ok, err := b.svc.cmds.TakeCommand(tctx, b.cfg.ID, ls.id, "")
		cancel()
		if err != nil {
			b.log.Warn("take a queued command", "session", ls.id, "error", err.Error())
			return
		}
		if !ok {
			// Another replica ran them, or they were taken back.
			b.loadCommands(ctx, ls)
			return
		}
		if isReview(c.ID) {
			if b.runReview(ctx, ls, c) {
				actx, cancel := context.WithTimeout(ctx, cmdEventTimeout)
				_, aerr := b.svc.cmds.AddCommand(actx, b.cfg.ID, ls.id, c)
				cancel()
				if aerr != nil {
					b.log.Warn("put a queued review back", "session", ls.id, "error", aerr.Error())
				}
				b.cmdEvent(ls.id, hub.KindCommandQueued, hub.HeldInput{ID: c.ID, Text: c.Text})
				return
			}
			continue
		}
		_, arg, _ := hub.SlashCommand(c.Text)
		if arg == "" && ls.compactedSince(c.At) {
			// Hermes compacted the chat itself while the command waited: it is done.
			b.cmdEvent(ls.id, hub.KindCommandDone, hub.HeldInput{ID: c.ID, Message: "Already compacted while the turn ran."})
			continue
		}
		b.cmdEvent(ls.id, hub.KindCommandStarted, hub.HeldInput{ID: c.ID, Text: c.Text})
		var res hub.PromptResult
		deadline := time.Now().Add(cmdBusyWait)
		for {
			rctx, cancel := context.WithTimeout(ctx, compressTimeout+time.Minute)
			res, err = b.svc.compress(rctx, b, ls.id, arg)
			cancel()
			if !errors.Is(err, hub.ErrBusy) || time.Now().After(deadline) {
				break
			}
			time.Sleep(cmdBusyRetry)
		}
		switch {
		case errors.Is(err, hub.ErrBusy), errors.Is(err, hub.ErrBackendAway):
			// Not now: it stays queued for the next end of a turn.
			actx, cancel := context.WithTimeout(ctx, cmdEventTimeout)
			_, aerr := b.svc.cmds.AddCommand(actx, b.cfg.ID, ls.id, c)
			cancel()
			if aerr != nil {
				b.log.Warn("put a queued command back", "session", ls.id, "error", aerr.Error())
			}
			b.cmdEvent(ls.id, hub.KindCommandQueued, hub.HeldInput{ID: c.ID, Text: c.Text})
			return
		case err != nil:
			b.cmdEvent(ls.id, hub.KindCommandDone, hub.HeldInput{ID: c.ID, Message: "Could not run " + c.Text + ": " + err.Error()})
		default:
			b.cmdEvent(ls.id, hub.KindCommandDone, hub.HeldInput{ID: c.ID, Message: res.Output})
		}
	}
}

// cancelCommand takes a queued command back before it runs. It reports
// false when the command is not queued: it runs already, or never was.
func (s *Service) cancelCommand(ctx context.Context, b *backend, sessionID, id string) (bool, error) {
	_, ok, err := s.cmds.TakeCommand(ctx, b.cfg.ID, sessionID, id)
	if err != nil || !ok {
		return false, err
	}
	b.cmdEvent(sessionID, hub.KindCommandCancelled, hub.HeldInput{ID: id})
	return true, nil
}

// resumeCommands attaches the chats that have queued commands, after a
// restart: their turn may end with no page open, and the command still runs.
func (s *Service) resumeCommands(ctx context.Context) {
	for attempt := 0; attempt < 6 && ctx.Err() == nil; attempt++ {
		refs, err := s.cmds.CommandChats(ctx)
		if err != nil {
			s.log.Warn("list chats with queued commands", "error", err.Error())
		}
		left := false
		for _, r := range refs {
			b := s.backends[r.BackendID]
			if b == nil {
				continue
			}
			sctx, cancel := context.WithTimeout(ctx, s.opts.CallTimeout)
			ls, err := b.session(sctx, r.SessionID)
			cancel()
			if err != nil {
				left = true
				continue
			}
			ls.unpin()
		}
		if !left {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(attempt+1) * 5 * time.Second):
		}
	}
}

// compactedSince says whether Hermes compacted the chat's context after at.
func (ls *live) compactedSince(at time.Time) bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return !at.IsZero() && ls.compactedAt.After(at)
}
