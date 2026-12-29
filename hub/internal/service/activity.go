package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

var (
	_ hub.Activity  = (*Service)(nil)
	_ hub.ToolMover = (*Service)(nil)
	_ hub.Todos     = (*Service)(nil)
)

// maxSteer bounds a message to a subagent, maxBackground a /bg prompt.
const (
	maxSteer      = maxAnswer
	maxBackground = 1 << 20
)

// reasonProcessNotFound is process.kill's refusal of a process the session
// does not own (gateway/session_ancillary.py kill_process).
const reasonProcessNotFound = "process_not_found"

// Activity lists the session's subagents and background commands. The
// gateway answers for the named session only; delegation.status also lists
// every chat's subagents, which the hub drops.
func (s *Service) Activity(ctx context.Context, user, backendID, sessionID string) (hub.ActivityState, error) {
	out := hub.ActivityState{Subagents: []hub.Subagent{}, Processes: []hub.Process{}}
	err := s.withSession(ctx, user, backendID, sessionID, func(b *backend, ls *live) error {
		list, err := b.subagentList(ctx, ls, "")
		if err != nil {
			return err
		}
		capFinished(&list)
		out.SubagentsTotal, out.SubagentsNext = list.FinishedTotal, list.FinishedNext
		for _, r := range list.Subagents {
			sa := subagent(r)
			s.keepProgress(ctx, hub.SubagentKey{User: user, BackendID: backendID, SessionID: sessionID, SubagentID: sa.ID}, &sa)
			out.Subagents = append(out.Subagents, sa)
		}
		// The ones that ended come from the owner's stored data, so they stay
		// listed after a reload or a return to the chat.
		for _, f := range list.Finished {
			if !slices.ContainsFunc(out.Subagents, func(r hub.Subagent) bool { return r.ID == f.SubagentID }) {
				out.Subagents = append(out.Subagents, finishedSubagent(f))
			}
		}
		procs, err := b.processList(ctx, ls, "")
		if err != nil {
			return err
		}
		out.ProcessesTotal, out.ProcessesNext = procs.FinishedTotal, procs.FinishedNext
		for _, p := range procs.Processes {
			out.Processes = append(out.Processes, process(p))
		}
		out.Paused = b.pausedSwitch(func() (bool, error) {
			var st gateway.DelegationStatus
			err := b.read(ctx, ls, gateway.MethodDelegationStatus, map[string]any{}, &st)
			return st.Paused, err
		})
		return nil
	})
	return out, err
}

// firstPage is how many finished subagents the panel takes from an owner that
// does not page: the newest ones.
const firstPage = 50

// capFinished keeps the first page of an owner from before the pages, which
// lists every finished subagent of the chat (over a thousand locked the panel).
func capFinished(list *gateway.SubagentList) {
	if list.FinishedTotal > 0 || len(list.Finished) <= firstPage {
		return
	}
	list.FinishedTotal = len(list.Finished)
	slices.SortStableFunc(list.Finished, func(a, b gateway.FinishedSubagent) int {
		return cmp.Compare(deref(b.EndedAt), deref(a.EndedAt))
	})
	list.Finished = list.Finished[:firstPage]
}

// ActivityMore is the page of the chat's finished subagents or commands after
// the cursor an earlier answer gave. Nothing reads it before the user asks.
func (s *Service) ActivityMore(ctx context.Context, user, backendID, sessionID, kind, after string) (hub.ActivityPage, error) {
	out := hub.ActivityPage{Subagents: []hub.Subagent{}, Processes: []hub.Process{}}
	if after == "" || (kind != hub.ActivitySubagents && kind != hub.ActivityProcesses) {
		return out, fmt.Errorf("%w: a kind and a cursor are needed", hub.ErrBadValue)
	}
	err := s.withSession(ctx, user, backendID, sessionID, func(b *backend, ls *live) error {
		if kind == hub.ActivitySubagents {
			list, err := b.subagentList(ctx, ls, after)
			if err != nil {
				return err
			}
			for _, f := range list.Finished {
				out.Subagents = append(out.Subagents, finishedSubagent(f))
			}
			out.Total, out.Next = list.FinishedTotal, list.FinishedNext
			return nil
		}
		procs, err := b.processList(ctx, ls, after)
		if err != nil {
			return err
		}
		for _, p := range procs.Processes {
			out.Processes = append(out.Processes, process(p))
		}
		out.Total, out.Next = procs.FinishedTotal, procs.FinishedNext
		return nil
	})
	return out, err
}

// keepProgress keeps a listed subagent's start and tool count from moving
// backward. A restart hands a running subagent to a new Hermes process that
// may list a later start and a lower count; the hub shows the earliest start
// and the highest count it ever saw, stored so a hub restart keeps them.
func (s *Service) keepProgress(ctx context.Context, k hub.SubagentKey, sa *hub.Subagent) {
	if k.SubagentID == "" {
		return
	}
	if log := s.opts.SubagentLog; log != nil {
		started, tools, err := log.KeepSubagentProgress(ctx, k, sa.StartedAt, sa.ToolCount)
		if err == nil {
			sa.StartedAt, sa.ToolCount = started, tools
			return
		}
		s.log.Debug("subagent progress", "error", err.Error())
	}
	s.progressMu.Lock()
	defer s.progressMu.Unlock()
	if s.progress == nil {
		s.progress = map[hub.SubagentKey]subagentProgress{}
	}
	p := s.progress[k]
	if sa.StartedAt > 0 && (p.started <= 0 || sa.StartedAt < p.started) {
		p.started = sa.StartedAt
	}
	p.tools = max(p.tools, sa.ToolCount)
	s.progress[k] = p
	sa.StartedAt, sa.ToolCount = p.started, p.tools
}

type subagentProgress struct {
	started float64
	tools   int
}

// subagents are the session's running subagents: the ones a control call may act on.
func (b *backend) subagents(ctx context.Context, ls *live) ([]gateway.SubagentRow, error) {
	res, err := b.subagentList(ctx, ls, "")
	return res.Subagents, err
}

// subagentList is subagent.list: the running subagents and one page of the ones
// that ended, the first or, with a cursor, the one after it.
func (b *backend) subagentList(ctx context.Context, ls *live, after string) (gateway.SubagentList, error) {
	var res gateway.SubagentList
	if err := b.read(ctx, ls, gateway.MethodSubagentList, pageParams(ls, after), &res); err != nil {
		return res, refusal(err)
	}
	return res, nil
}

// processList is process.list: the running commands and one page of the ones
// that finished.
func (b *backend) processList(ctx context.Context, ls *live, after string) (gateway.ProcessList, error) {
	var res gateway.ProcessList
	if err := b.read(ctx, ls, gateway.MethodProcessList, pageParams(ls, after), &res); err != nil {
		return res, refusal(err)
	}
	return res, nil
}

// pageParams are the params of a read of the first page (the session alone, which
// every owner takes) or of the page after a cursor.
func pageParams(ls *live, after string) any {
	if after == "" {
		return gateway.SessionParams{SessionID: ls.id}
	}
	return gateway.FinishedPageParams{SessionID: ls.id, FinishedAfter: after}
}

// finishedSubagent is a subagent of the chat that ended, as the owner lists it
// from stored data: it takes no message and has no tail.
func finishedSubagent(f gateway.FinishedSubagent) hub.Subagent {
	return hub.Subagent{ID: f.SubagentID, ParentID: deref(f.ParentID), Goal: f.Goal, Model: deref(f.Model),
		StartedAt: deref(f.StartedAt), EndedAt: deref(f.EndedAt), Status: f.Status, StopCause: deref(f.StopCause),
		FailureReason: deref(f.FailureReason), ToolCount: deref(f.ToolCount), ChildSessionID: deref(f.ChildSessionID)}
}

func deref[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}

func subagent(r gateway.SubagentRow) hub.Subagent {
	sa := subagentRow(r)
	if t := r.Todo; t != nil {
		b := &hub.TodoBrief{Current: make([]hub.TodoCurrent, 0, len(t.Current)), Counts: t.Counts, Revision: t.Revision}
		for _, c := range t.Current {
			b.Current = append(b.Current, hub.TodoCurrent{ID: c.ID, Content: c.Content})
		}
		if b.Counts == nil {
			b.Counts = map[string]int{}
		}
		sa.Todo = b
	}
	return sa
}

func subagentRow(r gateway.SubagentRow) hub.Subagent {
	return hub.Subagent{ID: r.SubagentID, ParentID: deref(r.ParentID), Depth: deref(r.Depth), Goal: r.Goal,
		Model: deref(r.Model), StartedAt: deref(r.StartedAt), Status: deref(r.Status), ToolCount: deref(r.ToolCount),
		LastTool: deref(r.LastTool), LastPreview: deref(r.LastPreview), AcceptingSteer: deref(r.AcceptingSteer), ChildSessionID: deref(r.ChildSessionID), WaitingOn: r.WaitingOn}
}

func process(p gateway.ProcessRow) hub.Process {
	return hub.Process{ID: p.SessionID, Command: p.Command, Running: p.Status == "running", ExitCode: p.ExitCode,
		StartedAt: deref(p.StartedEpoch), ExitedAt: deref(p.ExitedAt), Reason: deref(p.CompletionReason), Output: p.OutputTail}
}

// ownSubagent runs fn when subagentID is a subagent the session runs now.
// The gateway checks this too; the hub does not rely on it alone.
func (s *Service) ownSubagent(ctx context.Context, user, backendID, sessionID, subagentID string,
	fn func(*backend, *live) error) error {
	if subagentID == "" {
		return hub.ErrUnknownSubagent
	}
	return s.withSession(ctx, user, backendID, sessionID, func(b *backend, ls *live) error {
		subs, err := b.subagents(ctx, ls)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(subs, func(r gateway.SubagentRow) bool { return r.SubagentID == subagentID }) {
			return hub.ErrUnknownSubagent
		}
		return fn(b, ls)
	})
}

// SubagentTail is the end of a running subagent's transcript.
func (s *Service) SubagentTail(ctx context.Context, user, backendID, sessionID, subagentID string) (hub.SubagentTail, error) {
	var out hub.SubagentTail
	err := s.ownSubagent(ctx, user, backendID, sessionID, subagentID, func(b *backend, ls *live) error {
		var res gateway.SubagentTail
		if err := b.read(ctx, ls, gateway.MethodSubagentTail, gateway.SubagentParams{SessionID: ls.id, SubagentID: subagentID}, &res); err != nil {
			return refusal(err)
		}
		out = hub.SubagentTail{Available: res.Available, Text: res.Text, Truncated: res.Truncated}
		return nil
	})
	return out, err
}

// SteerSubagent queues text for a running subagent.
func (s *Service) SteerSubagent(ctx context.Context, user, backendID, sessionID, subagentID, text string) error {
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return fmt.Errorf("%w: the message is empty", hub.ErrBadValue)
	case len(text) > maxSteer:
		return fmt.Errorf("%w: the message is too long", hub.ErrBadValue)
	}
	return s.ownSubagent(ctx, user, backendID, sessionID, subagentID, func(b *backend, ls *live) error {
		var res gateway.SteerResult
		if err := b.call(ctx, ls, gateway.MethodSubagentSteer,
			gateway.SteerParams{SessionID: ls.id, SubagentID: subagentID, Text: text}, &res); err != nil {
			return refusal(err)
		}
		// "delivered": the subagent was waiting on its background job and the message woke it at once.
		if res.Status != "queued" && res.Status != "delivered" {
			return hub.ErrSteerRejected
		}
		s.recordSteer(ctx, user, backendID, sessionID, subagentID, text)
		return nil
	})
}

// StopSubagent interrupts a running subagent.
func (s *Service) StopSubagent(ctx context.Context, user, backendID, sessionID, subagentID string) error {
	return s.ownSubagent(ctx, user, backendID, sessionID, subagentID, func(b *backend, ls *live) error {
		var res gateway.InterruptResult
		if err := b.call(ctx, ls, gateway.MethodSubagentInterrupt,
			gateway.SubagentParams{SessionID: ls.id, SubagentID: subagentID}, &res); err != nil {
			return refusal(err)
		}
		if !res.Found {
			return hub.ErrUnknownSubagent
		}
		return nil
	})
}

// StopProcess kills one background command of the session, never a
// process of another chat: the hub checks it in the session's own list
// first, and process.kill checks it again.
func (s *Service) StopProcess(ctx context.Context, user, backendID, sessionID, processID string) error {
	if processID == "" {
		return hub.ErrUnknownProcess
	}
	return s.withSession(ctx, user, backendID, sessionID, func(b *backend, ls *live) error {
		var procs gateway.ProcessList
		if err := b.read(ctx, ls, gateway.MethodProcessList, gateway.SessionParams{SessionID: ls.id}, &procs); err != nil {
			return refusal(err)
		}
		if !slices.ContainsFunc(procs.Processes, func(p gateway.ProcessRow) bool { return p.SessionID == processID }) {
			return hub.ErrUnknownProcess
		}
		var res gateway.ProcessKillResult
		err := b.call(ctx, ls, gateway.MethodProcessKill, gateway.ProcessKillParams{SessionID: ls.id, ProcessID: processID}, &res)
		var rerr *gateway.RPCError
		if errors.As(err, &rerr) && rerr.Message == reasonProcessNotFound {
			return hub.ErrUnknownProcess
		}
		return refusal(err)
	})
}

// PauseSubagents sets Hermes's switch for new subagents. The gateway
// checks that the hub may control the session; the switch covers every
// chat of the backend.
func (s *Service) PauseSubagents(ctx context.Context, user, backendID, sessionID string, paused bool) (bool, error) {
	var out gateway.DelegationStatus
	err := s.withSession(ctx, user, backendID, sessionID, func(b *backend, ls *live) error {
		if err := b.call(ctx, ls, gateway.MethodDelegationPause, gateway.DelegationPauseParams{SessionID: ls.id, Paused: paused}, &out); err != nil {
			return refusal(err)
		}
		b.setPaused(out.Paused)
		return nil
	})
	return out.Paused, err
}

// Background starts a /bg prompt and reports it to the session's viewers
// as a background.start event, so each of them can show it while it runs.
func (s *Service) Background(ctx context.Context, user, backendID, sessionID, text string) (string, error) {
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return "", fmt.Errorf("%w: the prompt is empty", hub.ErrBadValue)
	case len(text) > maxBackground:
		return "", fmt.Errorf("%w: the prompt is too long", hub.ErrBadValue)
	}
	var res gateway.BackgroundResult
	err := s.withSession(ctx, user, backendID, sessionID, func(b *backend, ls *live) error {
		if err := b.call(ctx, ls, gateway.MethodPromptBackground, gateway.BackgroundParams{SessionID: ls.id, Text: text}, &res); err != nil {
			return refusal(err)
		}
		if res.TaskID == "" {
			return errors.New("the backend did not start the prompt")
		}
		ls.backgroundStarted(res.TaskID, text)
		return nil
	})
	return res.TaskID, err
}

// BackgroundTool asks Hermes to move the turn's running terminal command
// to the background. Hermes only asks: the command hands its process over
// when it next checks, and tools that are not commands go on as they are.
func (s *Service) BackgroundTool(ctx context.Context, user, backendID, sessionID, toolCallID string) error {
	return s.withSession(ctx, user, backendID, sessionID, func(b *backend, ls *live) error {
		c, err := b.ensure(ctx, ls)
		if err != nil {
			return refusal(err)
		}
		cctx, cancel := b.timeout(ctx)
		capable := b.capable(cctx, c, gateway.CapToolBackground)
		cancel()
		if !capable {
			return hub.ErrNoToolBackground
		}
		ls.mu.Lock()
		gen := ls.generation
		ls.mu.Unlock()
		var res gateway.BackgroundToolResult
		if err := b.call(ctx, ls, gateway.MethodBackgroundTool,
			gateway.BackgroundToolParams{SessionID: ls.id, ExecutionGeneration: gen, ToolCallID: toolCallID}, &res); err != nil {
			return refusal(err)
		}
		if res.Status != gateway.BackgroundToolRequested {
			return hub.ErrNoRunningTool
		}
		return nil
	})
}

// capable reports whether runtime.describe on c lists capability. The
// list is read once per connection; a failed read counts as no.
func (b *backend) capable(ctx context.Context, c *gateway.Client, capability string) bool {
	ok, err := b.hasCapability(ctx, c, capability)
	if err != nil {
		b.log.Debug(gateway.MethodRuntimeDescribe, "error", err.Error())
	}
	return ok
}

func (b *backend) hasCapability(ctx context.Context, c *gateway.Client, capability string) (bool, error) {
	b.capsMu.Lock()
	defer b.capsMu.Unlock()
	if b.capsOf != c {
		var d gateway.RuntimeDescription
		if err := c.CallRead(ctx, b.svc.opts.CallTimeout, gateway.MethodRuntimeDescribe, map[string]any{}, &d); err != nil {
			var rpc *gateway.RPCError
			if !errors.As(err, &rpc) || rpc.Code != gateway.CodeMethodNotFound {
				return false, err
			}
		}
		b.capsOf, b.caps = c, d.Capabilities
	}
	return slices.Contains(b.caps, capability), nil
}

func (ls *live) resume(ctx context.Context, c *gateway.Client, snap *gateway.Snapshot) error {
	p := ls.b.resumeParams(ctx, c, ls.id)
	if !p.ForInput && ls.b.capable(ctx, c, gateway.CapResumeForInput) {
		ls.mu.Lock()
		if ls.inputWaiters > 0 {
			p.ForInput = true
		} else {
			ls.promoteResume = make(chan struct{})
			p.Promote = ls.promoteResume
		}
		ls.mu.Unlock()
		defer func() {
			ls.mu.Lock()
			ls.promoteResume = nil
			ls.mu.Unlock()
		}()
	}
	return c.Call(ctx, gateway.MethodSessionResume, p, snap)
}

// resumeParams is session.resume's params for a session on c: with the
// tail window when the gateway takes it, else the whole transcript (an
// older Hermes refuses a parameter it does not know).
func (b *backend) resumeParams(ctx context.Context, c *gateway.Client, sessionID string) gateway.ResumeParams {
	p := gateway.ResumeParams{SessionID: sessionID}
	if b.capable(ctx, c, gateway.CapResumeTail) {
		p = gateway.TailResumeParams(sessionID)
	}
	p.ForInput = ctx.Value(inputResumeKey{}) == true && b.capable(ctx, c, gateway.CapResumeForInput)
	return p
}

// Todos reads the stored to-do list of the session, or of one of its
// subagents (session.todos). A backend that does not know the method, or a
// subagent with no stored list, reads as an empty list, never an error.
func (s *Service) Todos(ctx context.Context, user, backendID, sessionID, subagentID string) (hub.TodoList, error) {
	out := hub.TodoList{Todos: []hub.TodoItem{}}
	err := s.withSession(ctx, user, backendID, sessionID, func(b *backend, ls *live) error {
		var res gateway.SessionTodos
		err := b.read(ctx, ls, gateway.MethodSessionTodos, gateway.SessionTodosParams{SessionID: ls.id, SubagentID: subagentID}, &res)
		if err != nil {
			if noTodos(err, subagentID != "") {
				return nil
			}
			return refusal(err)
		}
		out.Supported = true
		out.Running = deref(res.Running)
		if st := res.TodoState; st != nil {
			out.Revision = st.Revision
			for _, it := range st.Todos {
				out.Todos = append(out.Todos, hub.TodoItem{ID: it.ID, Content: it.Content, Status: it.Status, Parent: it.Parent, Notes: it.Notes, Owner: it.Owner})
			}
		}
		return nil
	})
	return out, err
}

// noTodos says whether a session.todos refusal means there is no list to
// show: the backend predates the method, or the named subagent is not one
// the chat knows.
func noTodos(err error, sub bool) bool {
	var rerr *gateway.RPCError
	if !errors.As(err, &rerr) {
		return false
	}
	switch {
	case rerr.Code == gateway.CodeMethodNotFound, strings.Contains(rerr.Message, "unknown method"), rerr.Message == "method_not_found":
		return true
	case sub && rerr.Message == gateway.ReasonNotFound:
		return true
	}
	return false
}
