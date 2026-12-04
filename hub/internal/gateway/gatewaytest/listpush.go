package gatewaytest

import (
	"context"
	"slices"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
)

const (
	scopeStored = "stored"
	scopeLive   = "live"
)

// liveRowFlags adds archived and hidden to a live row, as a Hermes that pushes does.
func (g *Gateway) liveRowFlags(row map[string]any, scope string, s *Session) {
	if scope == scopeLive && g.liveFlags {
		row["archived"], row["hidden"] = s.Archived, false
	}
}

// PushLists makes the fake a Hermes that pushes chat list changes: runtime.describe lists
// gateway.CapSessionsChangedIDs and each live session.list row carries archived and hidden.
func (g *Gateway) PushLists() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !slices.Contains(g.caps, gateway.CapSessionsChangedIDs) {
		g.caps = append(g.caps, gateway.CapSessionsChangedIDs)
	}
	g.liveFlags = true
}

// SessionsChangedRunning sends sessions.changed with ids (nil leaves the key out) and
// running as given.
func (g *Gateway) SessionsChangedRunning(ids, running []string) {
	payload := map[string]any{gateway.KeyRunning: slices.Clone(running)}
	if ids != nil {
		payload[gateway.KeySessionIDs] = slices.Clone(ids)
	}
	g.sendChanged(payload)
}

// SessionsChanged sends the global sessions.changed event to every connection, as
// Hermes's change watcher does: ids are the chats whose rows moved (nil leaves the key
// out: unknown), and running every chat with a turn running now (nil leaves it out).
// It sends what the fake's own sessions say when running is nil and PushLists is on.
func (g *Gateway) SessionsChanged(ids []string) {
	g.mu.Lock()
	payload := map[string]any{}
	if ids != nil {
		payload[gateway.KeySessionIDs] = slices.Clone(ids)
	}
	if g.liveFlags {
		running := []string{}
		for id, s := range g.sessions {
			if s.Running {
				running = append(running, id)
			}
		}
		slices.Sort(running)
		payload[gateway.KeyRunning] = running
	}
	g.mu.Unlock()
	g.sendChanged(payload)
}

func (g *Gateway) sendChanged(payload map[string]any) {
	g.mu.Lock()
	conns := make([]*conn, 0, len(g.conns))
	for c := range g.conns {
		conns = append(conns, c)
	}
	g.mu.Unlock()
	ev := map[string]any{kType: gateway.SessionsChangedEvent, kSessionID: "", kPayload: payload}
	for _, c := range conns {
		c.send(context.Background(), map[string]any{kJSONRPC: jsonRPCVersion, kMethod: kEvent, kParams: ev})
	}
}

// ListCalls counts the session.list calls by kind: "stored" a stored page, "ids" a lookup
// by id, "live" a live list.
func (g *Gateway) ListCalls() map[string]int {
	out := map[string]int{}
	for _, c := range g.Calls() {
		if c.Method != gateway.MethodSessionList {
			continue
		}
		switch _, ids := c.Params[kSessionIDs]; {
		case ids:
			out["ids"]++
		case c.Params[kScope] == scopeStored:
			out["stored"]++
		default:
			out["live"]++
		}
	}
	return out
}

// SetSubagentStatus sets the status subagent.list reports for one subagent of a session.
func (g *Gateway) SetSubagentStatus(sessionID, subagentID, status string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	s := g.sessions[sessionID]
	for i := range s.Subagents {
		if s.Subagents[i].SubagentID == subagentID {
			st := status
			s.Subagents[i].Status = &st
		}
	}
}
