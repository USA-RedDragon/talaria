package service

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
)

// A chat's Activity panel (its subagents, background commands and plan) is pushed to
// the pages that show the chat, read again when an event says it changed, not every
// few seconds. WatchActivity says when.

// toolTerminal is the terminal tool's name.
const toolTerminal = "terminal"

// pausedFor is how long the hub trusts the pause switch it read: it changes only when
// a user flips it, through the hub (PauseSubagents) or another client.
const pausedFor = 5 * time.Minute

// actWatchers are the WatchActivity channels of a backend's chats.
type actWatchers struct {
	mu sync.Mutex
	by map[string]map[chan struct{}]bool
}

// WatchActivity returns a channel that gets a value whenever an event of the chat may
// have changed its activity: a subagent that starts or ends, a turn that ends, a plan
// that changes, a command that may have gone to the background. One value stands for
// all since. The hub must follow the chat (a stream has it open) for events to come.
func (s *Service) WatchActivity(ctx context.Context, backendID, sessionID string) <-chan struct{} {
	ch := make(chan struct{}, 1)
	b := s.backends[backendID]
	if b == nil {
		return ch
	}
	w := &b.acts
	w.mu.Lock()
	if w.by == nil {
		w.by = map[string]map[chan struct{}]bool{}
	}
	if w.by[sessionID] == nil {
		w.by[sessionID] = map[chan struct{}]bool{}
	}
	w.by[sessionID][ch] = true
	w.mu.Unlock()
	go func() {
		<-ctx.Done()
		w.mu.Lock()
		delete(w.by[sessionID], ch)
		if len(w.by[sessionID]) == 0 {
			delete(w.by, sessionID)
		}
		w.mu.Unlock()
	}()
	return ch
}

// activityEvent is whether an event of a chat may change what its Activity panel lists.
func activityEvent(kind string, data json.RawMessage) bool {
	switch kind {
	case "subagent.spawn_requested", "subagent.start", "subagent.complete", "todo.updated",
		"message.complete", "background.start", "background.complete", "snapshot":
		return true
	case "tool.complete":
		var p struct {
			Name string `json:"name"`
		}
		_ = json.Unmarshal(data, &p)
		// A command may have gone to the background; a plan or a delegation changed.
		return p.Name == toolTerminal || p.Name == "process" || strings.HasPrefix(p.Name, "todo") || p.Name == "delegate_task"
	}
	return false
}

// activityKick wakes the WatchActivity channels of a chat.
func (b *backend) activityKick(sessionID string) {
	b.acts.mu.Lock()
	defer b.acts.mu.Unlock()
	for ch := range b.acts.by[sessionID] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// pausedSwitch is Hermes's switch for new subagents, read at most once per pausedFor.
func (b *backend) pausedSwitch(read func() (bool, error)) bool {
	b.pausedMu.Lock()
	defer b.pausedMu.Unlock()
	if !b.pausedAt.IsZero() && time.Since(b.pausedAt) < pausedFor {
		return b.paused
	}
	p, err := read()
	if err != nil {
		b.log.Debug(gateway.MethodDelegationStatus, "error", err.Error())
		return b.paused
	}
	b.paused, b.pausedAt = p, time.Now()
	return p
}

// setPaused notes the switch as a pause through the hub set it.
func (b *backend) setPaused(p bool) {
	b.pausedMu.Lock()
	defer b.pausedMu.Unlock()
	b.paused, b.pausedAt = p, time.Now()
}
