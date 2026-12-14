package gatewaytest

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"slices"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
)

const (
	kSubagentID  = "subagent_id"
	kProfile     = "profile"
	kProcessID   = "process_id"
	kPaused      = "paused"
	kTaskID      = "task_id"
	statusRun    = "running"
	kRunning     = "running"
	statusKill   = "killed"
	kTruncated   = "truncated"
	kInterrupted = "interrupted"
	kNotFound    = "not_found"
)

// Steer is one message the fake queued for a subagent.
type Steer struct {
	SessionID, SubagentID, Text string
}

// SetPaused sets the gateway's switch for new subagents.
func (g *Gateway) SetPaused(paused bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.paused = paused
}

// Steers lists the messages subagent.steer queued.
func (g *Gateway) Steers() []Steer {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.steers)
}

// sessionLocked is the session a session-scoped activity call names, as
// gateway/session_ancillary.py checks it: only the listed keys, a
// non-empty session_id of a live session.
func (g *Gateway) sessionLocked(p map[string]any, allowed ...string) (*Session, string) {
	if !onlyKeys(p, append(allowed, kSessionID, kProfile)...) || str(p, kSessionID) == "" {
		return nil, errInvalidParams
	}
	s := g.sessions[str(p, kSessionID)]
	if s == nil {
		return nil, kNotFound
	}
	return s, ""
}

const (
	kFinishedLimit = "finished_limit"
	kFinishedAfter = "finished_after"
	kFinished      = "finished"
	kProcess       = "process"
	kSubagent      = "subagent"
	// defaultPage and maxPage are Hermes's page sizes of the finished ones
	// (gateway/session_finished_subagents.py).
	defaultPage = 50
	maxPage     = 200
)

// cursor is the opaque finished_after of a page: the list it pages, the chat,
// and the (time, id) of the last row of the page before, as Hermes encodes it.
func cursor(list, session string, at float64, id string) string {
	raw, err := json.Marshal([4]cursorPart{{S: list}, {S: session}, {N: at}, {S: id}})
	if err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// cursorPart is one element of a cursor: a name or a time.
type cursorPart struct {
	S string
	N float64
}

func (c cursorPart) MarshalJSON() ([]byte, error) {
	if c.S == "" {
		return json.Marshal(c.N)
	}
	return json.Marshal(c.S)
}

// readCursor decodes a finished_after, or reports it is none of this chat's list.
func readCursor(v any, list, session string) (at float64, id string, ok bool) {
	text, _ := v.(string)
	raw, err := base64.RawURLEncoding.DecodeString(text)
	if err != nil {
		return 0, "", false
	}
	var parts []any
	if json.Unmarshal(raw, &parts) != nil || len(parts) != 4 || parts[0] != list || parts[1] != session {
		return 0, "", false
	}
	at, ok1 := parts[2].(float64)
	id, ok2 := parts[3].(string)
	return at, id, ok1 && ok2 && id != ""
}

// page cuts rows, newest first by (time, id), to the page after the cursor in p
// and returns it with the next cursor, as Hermes does (a keyset, never an offset).
func page[T any](p map[string]any, list, session string, rows []T, key func(T) (float64, string)) (out []T, next string, rerr string) {
	limit := defaultPage
	if v, ok := p[kFinishedLimit].(float64); ok {
		limit = int(v)
	}
	limit = min(max(limit, 1), maxPage)
	slices.SortFunc(rows, func(a, b T) int {
		ta, ia := key(a)
		tb, ib := key(b)
		return cmp.Or(cmp.Compare(tb, ta), cmp.Compare(ib, ia))
	})
	if _, given := p[kFinishedAfter]; given {
		at, id, ok := readCursor(p[kFinishedAfter], list, session)
		if !ok {
			return nil, "", "invalid_cursor"
		}
		rows = slices.DeleteFunc(slices.Clone(rows), func(r T) bool {
			t, i := key(r)
			return t > at || (t == at && i >= id)
		})
	}
	if len(rows) > limit {
		t, i := key(rows[limit-1])
		return rows[:limit], cursor(list, session, t, i), ""
	}
	return rows, "", ""
}

func (g *Gateway) hSubagentList(_ *conn, p map[string]any) (any, string, func()) {
	s, rerr := g.sessionLocked(p, kFinishedLimit, kFinishedAfter)
	if rerr != "" {
		return nil, rerr, nil
	}
	rows := s.Subagents
	if rows == nil {
		rows = []gateway.SubagentRow{}
	}
	all := slices.Clone(s.Finished)
	shown, next, rerr := page(p, kSubagent, s.ID, slices.Clone(all), func(f gateway.FinishedSubagent) (float64, string) {
		return deref(f.EndedAt), f.SubagentID
	})
	if rerr != "" {
		return nil, rerr, nil
	}
	if shown == nil {
		shown = []gateway.FinishedSubagent{}
	}
	return map[string]any{"subagents": rows, "delegations": []any{}, kFinished: shown, "finished_total": len(all),
		"finished_next": nilIfEmpty(next)}, "", nil
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func deref[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}
	return v
}

func (s *Session) subagent(id string) int {
	return slices.IndexFunc(s.Subagents, func(r gateway.SubagentRow) bool { return r.SubagentID == id })
}

func (g *Gateway) hSubagentTail(_ *conn, p map[string]any) (any, string, func()) {
	s, rerr := g.sessionLocked(p, kSubagentID)
	if rerr != "" {
		return nil, rerr, nil
	}
	id := str(p, kSubagentID)
	if s.subagent(id) < 0 {
		return map[string]any{kSubagentID: id, kAvailable: false, kText: "", kTruncated: false}, "", nil
	}
	return map[string]any{kSubagentID: id, "available": true, kText: "=== transcript ===\n" + id + " working", kTruncated: false}, "", nil
}

func (g *Gateway) hSubagentSteer(_ *conn, p map[string]any) (any, string, func()) {
	s, rerr := g.sessionLocked(p, kSubagentID, kText)
	if rerr != "" {
		return nil, rerr, nil
	}
	id, text := str(p, kSubagentID), str(p, kText)
	if id == "" || text == "" {
		return nil, errInvalidParams, nil
	}
	i := s.subagent(id)
	if i < 0 || s.Subagents[i].AcceptingSteer == nil || !*s.Subagents[i].AcceptingSteer {
		return map[string]any{kStatus: "rejected", kSubagentID: id, kText: text}, "", nil
	}
	g.steers = append(g.steers, Steer{SessionID: s.ID, SubagentID: id, Text: text})
	status := "queued"
	if st := s.Subagents[i].Status; st != nil && *st == "waiting" {
		status = "delivered" // Hermes wakes a waiting subagent with the text at once
	}
	return map[string]any{kStatus: status, kSubagentID: id, kText: text}, "", nil
}

func (g *Gateway) hSubagentInterrupt(_ *conn, p map[string]any) (any, string, func()) {
	s, rerr := g.sessionLocked(p, kSubagentID)
	if rerr != "" {
		return nil, rerr, nil
	}
	id := str(p, kSubagentID)
	i := s.subagent(id)
	if i < 0 {
		return map[string]any{"found": false, kSubagentID: id}, "", nil
	}
	row := s.Subagents[i]
	s.Subagents = slices.Delete(s.Subagents, i, i+1)
	g.publishLocked(s, "subagent.complete", map[string]any{"goal": row.Goal, "task_count": 1, "task_index": 0,
		kSubagentID: id, kStatus: kInterrupted, "input_tokens": 10, "output_tokens": 2})
	return map[string]any{"found": true, kSubagentID: id}, "", nil
}

func (g *Gateway) hProcessList(_ *conn, p map[string]any) (any, string, func()) {
	s, rerr := g.sessionLocked(p, kFinishedLimit, kFinishedAfter)
	if rerr != "" {
		return nil, rerr, nil
	}
	// The running ones come with the first page; the finished ones are paged.
	rows := []gateway.ProcessRow{}
	var done []gateway.ProcessRow
	for _, r := range s.Processes {
		if r.Status == statusRun {
			rows = append(rows, r)
		} else {
			done = append(done, r)
		}
	}
	if _, later := p[kFinishedAfter]; later {
		rows = []gateway.ProcessRow{}
	}
	shown, next, rerr := page(p, kProcess, s.ID, slices.Clone(done), func(r gateway.ProcessRow) (float64, string) {
		return deref(r.ExitedAt), r.SessionID
	})
	if rerr != "" {
		return nil, rerr, nil
	}
	return map[string]any{"processes": append(rows, shown...), "finished_total": len(done),
		"finished_next": nilIfEmpty(next)}, "", nil
}

func (g *Gateway) hProcessKill(_ *conn, p map[string]any) (any, string, func()) {
	s, rerr := g.sessionLocked(p, kProcessID)
	if rerr != "" {
		return nil, rerr, nil
	}
	i := slices.IndexFunc(s.Processes, func(r gateway.ProcessRow) bool { return r.SessionID == str(p, kProcessID) })
	if i < 0 {
		return nil, "process_not_found", nil
	}
	reason := statusKill
	s.Processes[i].Status, s.Processes[i].CompletionReason = "exited", &reason
	return map[string]any{kStatus: statusKill, kSessionID: s.Processes[i].SessionID}, "", nil
}

// hDelegationStatus answers for every session of the gateway, as
// tui_gateway/methods_session.py does.
func (g *Gateway) hDelegationStatus(_ *conn, _ map[string]any) (any, string, func()) {
	active := []gateway.SubagentRow{}
	for _, s := range g.sessions {
		active = append(active, s.Subagents...)
	}
	return map[string]any{"active": active, kPaused: g.paused, "max_spawn_depth": 1, "max_concurrent_children": 3}, "", nil
}

func (g *Gateway) hDelegationPause(_ *conn, p map[string]any) (any, string, func()) {
	paused, ok := p[kPaused].(bool)
	if !ok || !onlyKeys(p, kPaused, kSessionID, kProfile) {
		return nil, errInvalidParams, nil
	}
	if id := str(p, kSessionID); id != "" && g.sessions[id] == nil {
		return nil, kNotFound, nil
	}
	g.paused = paused
	return map[string]any{kPaused: paused}, "", nil
}

// hBackground starts a /bg prompt that answers at once with its text.
func (g *Gateway) hBackground(c *conn, p map[string]any) (any, string, func()) {
	s, rerr := g.sessionLocked(p, kText)
	if rerr != "" {
		return nil, rerr, nil
	}
	if _, ok := s.subs[c]; !ok {
		return nil, errDenied, nil
	}
	text := str(p, kText)
	if text == "" {
		return nil, errInvalidParams, nil
	}
	id := "bg_" + randHex()[:6]
	return map[string]any{kTaskID: id}, "", func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.publishLocked(s, gateway.BackgroundCompleteEvent, map[string]any{kTaskID: id, kText: "done: " + text})
	}
}

// hRoster counts the running subagents and processes of every session.
func (g *Gateway) hRoster(_ *conn, _ map[string]any) (any, string, func()) {
	rows := []map[string]any{}
	for _, s := range g.sessions {
		bg := 0
		for _, r := range s.Processes {
			if r.Status == statusRun {
				bg++
			}
		}
		if len(s.Subagents) > 0 || bg > 0 {
			rows = append(rows, map[string]any{kSessionID: s.ID, "subagents": len(s.Subagents), "background": bg})
		}
	}
	return map[string]any{"sessions": rows}, "", nil
}

// hSessionInfo answers a session's info without subscribing, and
// not_found for a session the fake does not have
// (gateway/session_controls.py info).
func (g *Gateway) hSessionInfo(_ *conn, p map[string]any) (any, string, func()) {
	if len(p) != 1 || str(p, kSessionID) == "" {
		return nil, errInvalidParams, nil
	}
	s := g.sessions[str(p, kSessionID)]
	if s == nil {
		return nil, kNotFound, nil
	}
	return g.infoLocked(s, false), "", nil
}
