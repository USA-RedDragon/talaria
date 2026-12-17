package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

var _ hub.SubagentTranscripts = (*Service)(nil)

const (
	// subagentPage is the rows one session.transcript page of a subagent
	// asks for, subagentPages the pages one request reads at most.
	subagentPage  = 200
	subagentPages = 10
	// subagentEventsMax is the most events one answer has.
	subagentEventsMax = 500
)

// subagentLocks keeps two reads of one subagent from reading its transcript
// at once in this replica; the store's cursor check covers the others.
type subagentLocks struct {
	mu    sync.Mutex
	locks map[hub.SubagentKey]*sync.Mutex
}

func (l *subagentLocks) lock(k hub.SubagentKey) func() {
	l.mu.Lock()
	if l.locks == nil {
		l.locks = map[hub.SubagentKey]*sync.Mutex{}
	}
	m, ok := l.locks[k]
	if !ok {
		m = &sync.Mutex{}
		l.locks[k] = m
	}
	l.mu.Unlock()
	m.Lock()
	return m.Unlock
}

// subagentLiveWait bounds the live read of Hermes inside SubagentEvents, so a
// Hermes that is restarting or gone leaves the stored copy to answer fast.
const subagentLiveWait = 4 * time.Second

// SubagentEvents reads the steps of one subagent of the session after seq
// after. It reads what Hermes wrote since the last read into the hub's log
// first, so the steps stay after the subagent ends and Hermes forgets it;
// when Hermes cannot answer, the log alone answers. A user reads only the
// log of a chat on a backend they may use, under their own name.
func (s *Service) SubagentEvents(ctx context.Context, user, backendID, sessionID, subagentID string, after int64) (hub.SubagentEvents, error) {
	return s.subagentEvents(ctx, hub.SubagentKey{User: user, BackendID: backendID, SessionID: sessionID, SubagentID: subagentID}, 0, after, false)
}

// SubagentStreamPage commits at most one gateway page before returning.
// The next stream read can continue from its durable cursor after flushing.
func (s *Service) SubagentStreamPage(ctx context.Context, k hub.SubagentKey, epoch, after int64) (hub.SubagentEvents, error) {
	return s.subagentEvents(ctx, k, epoch, after, true)
}

func (s *Service) subagentEvents(ctx context.Context, k hub.SubagentKey, epoch, after int64, stream bool) (hub.SubagentEvents, error) {
	user, backendID, sessionID, subagentID := k.User, k.BackendID, k.SessionID, k.SubagentID
	out := hub.SubagentEvents{Events: []hub.SubagentEvent{}}
	if subagentID == "" || sessionID == "" {
		return out, hub.ErrUnknownSubagent
	}
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return out, err
	}
	log := s.opts.SubagentLog
	if log != nil {
		// On open or reconnect, drain durable steps before waiting behind a
		// live sync or an in-flight read. The stream follows immediately with
		// a live read from the cursor, including a reset if the epoch changed.
		if stream {
			if err := storedSteps(ctx, log, k, epoch, after, stream, &out); err != nil {
				return out, err
			}
			if len(out.Events) > 0 {
				out.More = true
				b.noteSubagentImages(sessionID, out.Events)
				return out, nil
			}
		}
		unlock := s.subagentLocks.lock(k)
		liveErr := s.syncSubagent(ctx, b, k, stream, &out)
		unlock()
		if errors.Is(liveErr, hub.ErrForbidden) || errors.Is(liveErr, hub.ErrUnknownBackend) {
			return out, liveErr
		}
		if liveErr != nil {
			s.log.Debug("subagent transcript", "error", liveErr.Error())
		}
		if err := storedSteps(ctx, log, k, epoch, after, stream, &out); err != nil {
			return out, err
		}
		if liveErr == nil {
			out.Live = true
		}
		b.noteSubagentImages(sessionID, out.Events)
		return out, nil
	}
	// Without a log the hub reads the whole transcript every time.
	var all []hub.SubagentEvent
	_, _, err = s.readChild(ctx, b, k, "", true, false, func(evs []hub.SubagentEvent, _ bool) { all = append(all, evs...) }, &out)
	for i := range all {
		all[i].Seq = int64(i + 1)
	}
	for _, e := range all {
		if e.Seq > after && len(out.Events) < subagentEventsMax {
			out.Events = append(out.Events, e)
		}
	}
	markCut(out.Events)
	if err == nil {
		out.Live = true
		b.noteSubagentImages(sessionID, out.Events)
	}
	return out, err
}

func storedSteps(ctx context.Context, log hub.SubagentLog, k hub.SubagentKey, sinceEpoch, after int64, stream bool, out *hub.SubagentEvents) error {
	_, epoch, err := log.SubagentCursor(ctx, k)
	if err != nil {
		return err
	}
	out.Epoch = epoch
	// A reset retains steers with their original sequence numbers. The SSE
	// client drops its entire old epoch, so include those earlier steps too.
	if stream && epoch != sinceEpoch {
		after = 0
	}
	evs, err := log.SubagentEvents(ctx, k, after, subagentEventsMax+1)
	if err != nil {
		return err
	}
	if len(evs) > subagentEventsMax {
		evs, out.More = evs[:subagentEventsMax], true
	}
	markCut(evs)
	out.Events = evs
	return nil
}

// subImagesMax bounds the images a chat remembers its subagents looked at.
const subImagesMax = 1024

// noteSubagentImages remembers the images the steps' vision calls looked at,
// so the chat serves them to the card of that step (offers). A subagent's
// calls are not in the chat's own rows. Updating that local allowlist must
// not resume the parent or wait on its subscription lock.
func (b *backend) noteSubagentImages(sessionID string, evs []hub.SubagentEvent) {
	var paths []string
	add := func(name string, args json.RawMessage) {
		if len(args) == 0 || !isVisionTool(name) {
			return
		}
		var a struct {
			ImageURL string `json:"image_url"`
		}
		if json.Unmarshal(args, &a) == nil && hub.MediaPath(a.ImageURL) && hub.ImagePath(a.ImageURL) {
			paths = append(paths, a.ImageURL)
		}
	}
	for _, e := range evs {
		if e.Type != hub.StepRow {
			continue
		}
		var r chatRow
		if json.Unmarshal(e.Row, &r) != nil {
			continue
		}
		add(r.Name, r.Args)
		for _, c := range r.ToolCalls {
			add(c.Function.Name, json.RawMessage(c.Function.Arguments))
		}
	}
	if len(paths) == 0 {
		return
	}
	// As in sessionOnce, reserve the parent by ID. If it has no viewer
	// yet, let normal idle detach retire it even if nobody opens the image.
	b.mu.Lock()
	defer b.mu.Unlock()
	ls := b.sessions[sessionID]
	if ls == nil {
		ls = newLive(b, sessionID)
		b.sessions[sessionID] = ls
		ls.idle()
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if ls.retired {
		return
	}
	if ls.subImages == nil || len(ls.subImages)+len(paths) > subImagesMax {
		ls.subImages = map[string]struct{}{}
	}
	for _, p := range paths {
		ls.subImages[p] = struct{}{}
	}
}

// syncSubagent reads what the subagent's transcript gained since the log's
// cursor into the log.
func (s *Service) syncSubagent(ctx context.Context, b *backend, k hub.SubagentKey, stream bool, out *hub.SubagentEvents) error {
	log := s.opts.SubagentLog
	from, _, err := log.SubagentCursor(ctx, k)
	if err != nil {
		return err
	}
	var pending []hub.SubagentEvent
	reset := false
	// Streams replay stored steps before syncing. Allow each incremental
	// read its normal deadline, even when Hermes needs longer than the
	// polling API's fallback budget. Never commit with an expired live timer.
	liveCtx := ctx
	if !stream {
		var cancel context.CancelFunc
		liveCtx, cancel = context.WithTimeout(ctx, subagentLiveWait)
		defer cancel()
	}
	to, found, err := s.readChild(liveCtx, b, k, from, false, stream, func(evs []hub.SubagentEvent, r bool) {
		if r && from != "" {
			pending, reset = nil, true
		}
		pending = append(pending, evs...)
	}, out)
	if err != nil || !found || to == from && len(pending) == 0 && !reset {
		return err
	}
	_, err = log.AppendSubagentEvents(ctx, k, from, to, reset, pending)
	if err != nil {
		out.More = false
	}
	return err
}

// readChild reads the child's transcript pages from cursor on and hands each
// page's events to take, with whether the page starts the transcript again.
// It returns the cursor to read on from and whether Hermes found the child.
//
// With retry the read waits out a restarting backend (backend.readConn); without
// it one failed try ends the read, for a caller that has the log to answer.
func (s *Service) readChild(ctx context.Context, b *backend, k hub.SubagentKey, cursor string, retry, stream bool,
	take func([]hub.SubagentEvent, bool), out *hub.SubagentEvents) (string, bool, error) {
	// session.transcript is a stored read. A subscription (and therefore
	// a parent session.resume) is not required to read the child's rows.
	c, err := b.conn(ctx)
	if err != nil {
		return cursor, false, refusal(err)
	}
	cctx, cancel := context.WithTimeout(ctx, b.svc.opts.CallTimeout)
	details := b.capable(cctx, c, gateway.CapTranscriptToolDetails)
	cancel()
	out.Details = details
	conv := newRowConverter()
	// A read that goes on from a cursor is past the goal.
	conv.goal = cursor != ""
	for range subagentPages {
		p := gateway.TranscriptParams{SessionID: k.SessionID, SubagentID: k.SubagentID, Cursor: cursor, Limit: subagentPage,
			Order: gateway.OrderOldest}
		if details {
			p.ToolDetails = hub.MaxStepResult
		}
		var r gateway.ChildTranscript
		if retry {
			err = b.readConn(ctx, gateway.MethodTranscript, p, &r)
		} else {
			pageCtx, cancelPage := context.WithTimeout(ctx, b.svc.opts.CallTimeout)
			err = c.Call(pageCtx, gateway.MethodTranscript, p, &r)
			cancelPage()
		}
		if err != nil {
			return cursor, false, refusal(err)
		}
		if !r.Available {
			out.Running = r.Running
			return cursor, false, nil
		}
		out.Running = r.Running
		if r.Reset {
			conv = newRowConverter()
		}
		conv.goalText, conv.context = deref(r.Goal), deref(r.Context)
		take(conv.rows(r.Rows), r.Reset)
		if r.NextCursor != nil {
			out.More = stream && len(r.Rows) > 0 && *r.NextCursor != cursor
			cursor = *r.NextCursor
		}
		if stream || len(r.Rows) == 0 || r.NextCursor == nil {
			break
		}
	}
	return cursor, true, nil
}

// Roles of transcript rows.
const (
	roleUser      = "user"
	roleAssistant = "assistant"
	roleTool      = "tool"
)

// rowConverter turns the child's transcript rows into steps. The first user
// row is the goal; every other row becomes a chat row (chatRow) that the
// page draws with the chat's own code.
type rowConverter struct {
	goal bool
	// goalText and context are the whole goal and context Hermes names for
	// the child: the goal replaces the text of the first user row (which
	// the transcript may carry cut or with notes added), and the context
	// follows it as a step of its own. Neither is cut.
	goalText, context string
}

func newRowConverter() *rowConverter { return &rowConverter{} }

// chatRow is a stored row as the chat's rows have it (the shape
// ChatView.row reads).
type chatRow struct {
	Role            string          `json:"role"`
	Text            string          `json:"text,omitempty"`
	Timestamp       float64         `json:"timestamp,omitempty"`
	DisplayKind     string          `json:"display_kind,omitempty"`
	Reasoning       string          `json:"reasoning,omitempty"`
	ToolCalls       []chatCall      `json:"tool_calls,omitempty"`
	ToolCallID      string          `json:"tool_call_id,omitempty"`
	Name            string          `json:"name,omitempty"`
	Args            json.RawMessage `json:"args,omitempty"`
	Content         *string         `json:"content,omitempty"`
	ResultSize      int             `json:"result_size,omitempty"`
	DisplayMetadata json.RawMessage `json:"display_metadata,omitempty"`
}

type chatCall struct {
	ID       string `json:"id"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func (c *rowConverter) rows(raw []json.RawMessage) []hub.SubagentEvent {
	var out []hub.SubagentEvent
	for _, r := range raw {
		var row gateway.TranscriptRow
		if json.Unmarshal(r, &row) != nil {
			continue
		}
		out = append(out, c.row(row)...)
	}
	return out
}

func (c *rowConverter) row(row gateway.TranscriptRow) []hub.SubagentEvent {
	// A row Hermes gave no time stays without one: stamping it with the time
	// of this read would show a column of steps all at the moment of the read.
	var at time.Time
	var secs float64
	if row.Timestamp != nil && *row.Timestamp > 0 {
		secs = *row.Timestamp
		at = time.UnixMilli(int64(secs * 1000)).UTC()
	}
	if row.RowKind == "compaction" {
		return []hub.SubagentEvent{{TS: at, Type: hub.StepCompaction, Text: capText(row.Text)}}
	}
	if row.Role == roleUser && !c.goal {
		c.goal = true
		text := capText(row.Text)
		if strings.TrimSpace(c.goalText) != "" {
			text = c.goalText
		}
		out := []hub.SubagentEvent{{TS: at, Type: hub.StepGoal, Text: text}}
		if strings.TrimSpace(c.context) != "" {
			out = append(out, hub.SubagentEvent{TS: at, Type: hub.StepContext, Text: c.context})
		}
		return out
	}
	r := chatRow{Role: row.Role, Timestamp: secs}
	switch row.Role {
	case roleUser:
		r.Text, r.DisplayKind = capText(row.Text), row.DisplayKind
	case roleAssistant:
		r.Text = capText(row.Text)
		if t := rawText(row.Reasoning); t != "" {
			r.Reasoning = capText(t)
		} else if t := rawText(row.ReasoningContent); t != "" {
			r.Reasoning = capText(t)
		}
		for _, tc := range row.ToolCalls {
			call := chatCall{ID: tc.ID}
			call.Function.Name = tc.Name
			call.Function.Arguments = string(compactArgs(tc.Args))
			if call.Function.Arguments == "" {
				call.Function.Arguments = "{}"
			}
			r.ToolCalls = append(r.ToolCalls, call)
		}
		if r.Text == "" && r.Reasoning == "" && len(r.ToolCalls) == 0 {
			return nil
		}
	case roleTool:
		r.ToolCallID, r.Name, r.Args = row.ToolCallID, row.Name, compactArgs(row.Args)
		if row.Result != nil {
			res := capText(*row.Result)
			r.Content, r.ResultSize = &res, row.ResultSize
		}
		r.DisplayMetadata = row.DisplayMetadata
	default:
		return nil
	}
	b, err := json.Marshal(r)
	if err != nil {
		return nil
	}
	return []hub.SubagentEvent{{TS: at, Type: hub.StepRow, Row: b}}
}

// rawText is a JSON string's text, or "".
func rawText(raw json.RawMessage) string {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// capText cuts s to hub.MaxStepResult characters.
func capText(s string) string {
	if utf8.RuneCountInString(s) <= hub.MaxStepResult {
		return s
	}
	r := []rune(s)
	return string(r[:hub.MaxStepResult])
}

// compactArgs keeps a call's arguments when they are a JSON object.
func compactArgs(raw json.RawMessage) json.RawMessage {
	var m map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &m) != nil || len(m) == 0 {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return b
}

// recordSteer keeps a message the user sent a subagent in its log.
func (s *Service) recordSteer(ctx context.Context, user, backendID, sessionID, subagentID, text string) {
	if s.opts.SubagentLog == nil {
		return
	}
	k := hub.SubagentKey{User: user, BackendID: backendID, SessionID: sessionID, SubagentID: subagentID}
	if _, err := s.opts.SubagentLog.AddSubagentSteer(ctx, k, text, time.Now()); err != nil {
		s.log.Warn("store subagent message", "error", err.Error())
	}
}
