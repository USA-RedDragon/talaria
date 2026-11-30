package service

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

var (
	_ hub.SubagentStreams     = (*Service)(nil)
	_ hub.SubagentToolOutputs = (*Service)(nil)
)

// WatchSubagent tells the caller when the chat's stream reports on the
// subagent (see hub.SubagentStreams). The watch keeps the chat subscribed.
func (s *Service) WatchSubagent(ctx context.Context, user, backendID, sessionID, subagentID string) (<-chan struct{}, func(), error) {
	if subagentID == "" || sessionID == "" {
		return nil, nil, hub.ErrUnknownSubagent
	}
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return nil, nil, err
	}
	ls, err := b.session(ctx, sessionID)
	if err != nil {
		return nil, nil, refusal(err)
	}
	ch := make(chan struct{}, 1)
	ls.mu.Lock()
	if ls.subWatch == nil {
		ls.subWatch = map[chan struct{}]string{}
	}
	ls.subWatch[ch] = subagentID
	ls.mu.Unlock()
	stop := func() {
		ls.mu.Lock()
		delete(ls.subWatch, ch)
		ls.mu.Unlock()
		ls.unpin()
	}
	return ch, stop, nil
}

// wakeSubagents tells the watches of the subagent a subagent event names.
// ls.mu is held.
func (ls *live) wakeSubagents(ev gateway.Event) {
	if len(ls.subWatch) == 0 || !strings.HasPrefix(ev.Type, "subagent.") {
		return
	}
	var p subagentEvent
	if json.Unmarshal(ev.Payload, &p) != nil {
		return
	}
	for ch, id := range ls.subWatch {
		if p.SubagentID != "" && p.SubagentID != id {
			continue
		}
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// SubagentToolOutput reads the subagent's transcript for the whole result
// of one call, as far as Hermes gives tool details (gateway.MaxToolDetails).
func (s *Service) SubagentToolOutput(ctx context.Context, user, backendID, sessionID, subagentID, callID string) (json.RawMessage, error) {
	if subagentID == "" || callID == "" {
		return nil, hub.ErrNoToolOutput
	}
	var found *string
	err := s.withSession(ctx, user, backendID, sessionID, func(b *backend, ls *live) error {
		c, err := b.ensure(ctx, ls)
		if err != nil {
			return refusal(err)
		}
		cctx, cancel := b.timeout(ctx)
		details := b.capable(cctx, c, gateway.CapTranscriptToolDetails)
		cancel()
		if !details {
			return hub.ErrNoToolOutput
		}
		cursor := ""
		for range subagentPages {
			p := gateway.TranscriptParams{SessionID: ls.id, SubagentID: subagentID, Cursor: cursor, Limit: subagentPage,
				Order: gateway.OrderOldest, ToolDetails: gateway.MaxToolDetails}
			var r gateway.ChildTranscript
			if err := b.read(ctx, ls, gateway.MethodTranscript, p, &r); err != nil {
				return refusal(err)
			}
			if !r.Available {
				return hub.ErrNoToolOutput
			}
			for _, raw := range r.Rows {
				var row gateway.TranscriptRow
				if json.Unmarshal(raw, &row) == nil && row.Role == roleTool && row.ToolCallID == callID && row.Result != nil {
					found = row.Result
					return nil
				}
			}
			if len(r.Rows) == 0 || r.NextCursor == nil {
				break
			}
			cursor = *r.NextCursor
		}
		return hub.ErrNoToolOutput
	})
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]string{"content": *found})
}

// markCut says on each tool row whose result the step cut how long the
// whole result is (output_size), as a chat's own cut rows say it, so the
// page offers to load the rest. Rows stored before keep their shape.
func markCut(evs []hub.SubagentEvent) {
	for i, e := range evs {
		if e.Type != hub.StepRow {
			continue
		}
		var r map[string]json.RawMessage
		if json.Unmarshal(e.Row, &r) != nil {
			continue
		}
		var role, content, call string
		var size int
		_ = json.Unmarshal(r["role"], &role)
		_ = json.Unmarshal(r["content"], &content)
		_ = json.Unmarshal(r["tool_call_id"], &call)
		_ = json.Unmarshal(r["result_size"], &size)
		if role != roleTool || call == "" || r["output_size"] != nil || size <= utf8.RuneCountInString(content) {
			continue
		}
		n, err := json.Marshal(size)
		if err != nil {
			continue
		}
		r["output_size"] = n
		if b, err := json.Marshal(r); err == nil {
			evs[i].Row = b
		}
	}
}
