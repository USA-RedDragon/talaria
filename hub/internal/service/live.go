package service

import (
	"bytes"
	"context"
	"encoding/json"
	"hash/fnv"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// live is the hub's subscription to one gateway session, shared by every
// viewer of it.
type live struct {
	b  *backend
	id string

	// opMu serializes subscribe, recover and detach.
	opMu   sync.Mutex
	client *gateway.Client

	mu            sync.Mutex
	inputWaiters  int
	promoteResume chan struct{}
	// subImages are the images the chat's subagents looked at, as their
	// steps named them: a step's card asks for the file through this chat,
	// whose own rows never name it (ls.mu; see noteSubagentImages).
	subImages map[string]struct{}
	// subWatch are the streams of the chat's subagents (WatchSubagent),
	// each told when the session reports on its subagent.
	subWatch map[chan struct{}]string
	// withPrompts is the last snapshot with prompts made (ls.mu).
	withPrompts promptedSnapshot
	// questions are the settled questions of subagents, oldest first
	// (clarify.settled data with the hub's time as at), and
	// questionsLoaded says the hub's copy of them was read (ls.mu).
	questions       []json.RawMessage
	questionsLoaded bool
	// joining groups readers waiting on a private refresh. A projection
	// collects just their snapshot and replay, outside the live sequence.
	joining    bool
	projection []hub.Event
	stale      bool
	retired    bool
	// gone is closed when a retired session has left the map, after the
	// gateway was told it is detached; nil when it was not retired by an idle detach.
	gone    chan struct{}
	pins    int
	cur     *gateway.Client
	pending bool
	early   []gateway.Event
	subID   string
	epoch   string
	gwSeq   int64
	// moving is the connection a move subscribes the session on, whose
	// frames wait in moveEarly for the cut; movedFrom is the connection
	// the session moved off, whose frames are dropped; prevEpoch and
	// prevSeq are where the session's stream was on it, so the frames the
	// next gateway relays from there (carried_from) are not shown twice
	// (see handover).
	moving    *gateway.Client
	moveEarly []gateway.Event
	// lastCursor is the cursor of the last event emitted (nextCursor).
	lastCursor hub.Cursor
	movedFrom  *gateway.Client
	prevEpoch  string
	prevSeq    int64
	generation int64
	// revision is the session's runtime revision, which session.mutate
	// is fenced on. Turns and settings changes move it.
	revision int64
	// sentFences is the fences the first send of each named request (hub.WithRequestID) carried,
	// newest last: a send again of it carries the same ones, or Hermes would take it for another
	// request. ls.mu is held.
	sentFences []sentFence
	prompts    map[string]gateway.Prompt
	inputs     map[string]gateway.PendingAdmission
	// texts remembers each pending input's text until its turn starts, so
	// message.start can carry it and a replay shows who said what.
	texts map[string]string
	// subs remembers each pending input's submission ID the same way, so
	// the end of a steer can name it after the pending list dropped it.
	subs map[string]string
	// turnAdmission is the admission of the running turn, "" when not
	// known; outcomes is what became of the admissions StopAndSend waits
	// for: "started", or the outcome their message.complete reported.
	turnAdmission string
	// steered holds the admissions the hub handed to the running turn
	// with prompt.steer_queued. A prompt sent again under the same ID
	// comes back as started, and this tells its steer from a turn of its
	// own. It is cleared when the turn ends: Hermes ends a steer with it.
	steered  map[string]bool
	outcomes map[string]string
	// late is set by the snapshot of a running turn whose events Hermes's
	// replay ring no longer had in full (it keeps 512 events, a long reply
	// streams thousands): the reply streaming now has lost its start, so
	// its deltas are held back until it ends (see holdLate). lateHeld says
	// a delta was held.
	late, lateHeld bool
	seq            int64
	snapshot       hub.Event
	ring           []hub.Event
	// modelAsk is the confirmation a model pick waits for, as the
	// session.updated payload that asked it, nil when none is pending
	// (modelask.go).
	modelAsk   json.RawMessage
	modelAskAt time.Time
	truncated  bool
	viewers    map[*viewer]struct{}
	idleTimer  *time.Timer
	// vision says whether the session's tools can read images, from the
	// latest info that listed them; nil when none did.
	vision *bool
	// title is the session's title, for notices.
	title string
	// provider is the provider the session last used, "" when unknown.
	provider string
	// turnStart is when the running turn started, or when the hub saw it
	// running first; zero while idle.
	turnStart time.Time
	// cmds are the slash commands the hub holds for the chat until its turn
	// ends, queued or running, as a snapshot lists them; cmdRun is set
	// while the runner works through them (ls.mu; see cmdq.go).
	cmds   []hub.Pending
	cmdRun bool
	// compactedAt is when Hermes last said it compacted the chat's context
	// (status.update compacted): a queued /compress older than that has
	// nothing left to do (ls.mu).
	compactedAt time.Time
	// review is the ID of the leftovers review the chat runs, "" when none;
	// reviewAt is when it went out, reviewGen the execution generation
	// Hermes admitted it in (0 until its receipt), reviewErr why the chat
	// refused one (see review.go). ls.mu guards them.
	review    string
	reviewAt  time.Time
	reviewGen int64
	reviewErr string
	// watched keeps the session subscribed with no viewer while it runs,
	// so the hub sees its prompts (see Service.Watch).
	watched bool
	// usage is the session's latest token counters, turnBase those at the
	// start of the running turn and turn its tokens so far; nil when not
	// known.
	usage    *counts
	turnBase *counts
	turn     *hub.TurnTokens
	// running are the tool calls that started and did not end, subagents
	// the subagents that run, and gates the approvals whose outcome the
	// hub works out from their tool call, by prompt ID.
	running   map[string]runningTool
	subagents map[string]bool
	gates     map[string]*gate
}

func (ls *live) canSee() *bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.vision
}

type viewer struct {
	// While a warm view loads, collect only this reader's racing events.
	waiting []hub.Event
	through hub.Cursor
	ch      chan hub.Event
	closed  bool
}

func newLive(b *backend, id string) *live {
	return &live{b: b, id: id, prompts: map[string]gateway.Prompt{}, viewers: map[*viewer]struct{}{},
		seq: time.Now().UnixMicro(), running: map[string]runningTool{}, subagents: map[string]bool{}, gates: map[string]*gate{}}
}

// setClient records the connection ls is subscribed on. ls.opMu is held.
func (ls *live) setClient(c *gateway.Client) {
	ls.client = c
	ls.mu.Lock()
	ls.cur = c
	ls.mu.Unlock()
}

func (ls *live) on(c *gateway.Client) bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return ls.cur == c
}

func (ls *live) onAlive() bool {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return alive(ls.cur)
}

func (ls *live) unpin() {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.pins--
	if ls.pins == 0 && len(ls.viewers) == 0 {
		ls.idleLocked()
	}
}

// fail tells viewers the session cannot be followed any more and drops them.
func (ls *live) fail(err error) {
	data, merr := json.Marshal(map[string]string{"message": err.Error()})
	if merr != nil {
		data = json.RawMessage(`{"message":"session lost"}`)
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.seq++
	ls.broadcast(hub.Event{Seq: ls.seq, Kind: hub.KindError, Data: data})
	for v := range ls.viewers {
		v.closed = true
		close(v.ch)
		delete(ls.viewers, v)
	}
	ls.idleLocked()
}

func (ls *live) viewerCount() int {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	return len(ls.viewers)
}

func (ls *live) abort() {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.pending, ls.early = false, nil
}

// flushEarly applies the frames that arrived while a request was in
// flight. ls.mu is held.
func (ls *live) flushEarly() {
	for _, ev := range ls.early {
		ls.apply(ev)
	}
	ls.pending, ls.early = false, nil
}

// newlyRead lists the steering inputs of a pending list that the running
// turn read since the last one: the hub learns of a read from the pending
// row's read flag, and tells viewers once. ls.mu is held.
func (ls *live) newlyRead(ps []gateway.PendingAdmission) []gateway.PendingAdmission {
	var out []gateway.PendingAdmission
	turn := runningAdmission(ps, ls.turnAdmission)
	for _, p := range ps {
		if p.Read && steering(p, turn) && !ls.inputs[p.AdmissionID].Read {
			out = append(out, p)
		}
	}
	return out
}

// emitRead tells viewers that the running turn read a steered input.
// ls.mu is held.
func (ls *live) emitRead(in gateway.PendingAdmission) {
	d := map[string]string{"admission_id": in.AdmissionID}
	if s := sub(in); s != "" {
		d["submission_id"] = s
	}
	if raw, err := json.Marshal(d); err == nil {
		ls.emit(hub.KindInputRead, raw)
	}
}

func (ls *live) setInputs(ps []gateway.PendingAdmission) {
	ls.inputs = map[string]gateway.PendingAdmission{}
	if ls.texts == nil {
		ls.texts = map[string]string{}
	}
	if ls.subs == nil {
		ls.subs = map[string]string{}
	}
	for _, p := range ps {
		ls.inputs[p.AdmissionID] = p
		ls.texts[p.AdmissionID] = p.Text
		if p.InputID != "" && gateway.Producer(p.InputID) == "" {
			ls.subs[p.AdmissionID] = p.InputID
		}
	}
}

// withText adds what the hub knows about the started input to a
// message.start payload: its text when the payload lacks one, "note" with
// its producer when Hermes queued the input itself (a cron result), so
// viewers do not show it as the user's message, and else the input's
// submission ID, so viewers can tell where the user sent it. ls.mu is held.
func (ls *live) withText(ev gateway.Event) json.RawMessage {
	return ls.startPayload(ev, true)
}

// startPayload is withText; withPrompt false leaves out the text of a
// user's input. ls.mu is held.
func (ls *live) startPayload(ev gateway.Event, withPrompt bool) json.RawMessage {
	if ev.AdmissionID == "" {
		return ev.Payload
	}
	text, ok := ls.texts[ev.AdmissionID]
	in, known := ls.inputs[ev.AdmissionID]
	if sub, listed := ls.subs[ev.AdmissionID]; !known && listed {
		// Hermes's queue drain drops the input from the pending list
		// before its turn starts: the start still names who sent it.
		in, known = gateway.PendingAdmission{AdmissionID: ev.AdmissionID, InputID: sub}, true
	}
	if !ok && !known {
		return ev.Payload
	}
	delete(ls.texts, ev.AdmissionID)
	note := gateway.Producer(in.InputID)
	var p map[string]any
	if json.Unmarshal(ev.Payload, &p) != nil || p == nil {
		p = map[string]any{}
	}
	switch s, _ := p["text"].(string); {
	case note != "":
		if s == "" {
			p["text"] = text
		}
		p["note"] = note
	case s == "" && withPrompt && text != "":
		p["text"] = text
	}
	if note == "" && in.InputID != "" {
		p[hub.StartSubmissionID] = in.InputID
	}
	if note == "" {
		p[hub.StartAdmissionID] = ev.AdmissionID
	}
	if _, has := p["authorship"]; !has && len(in.Authorship) > 0 {
		p["authorship"] = in.Authorship
	}
	out, err := json.Marshal(p)
	if err != nil {
		return ev.Payload
	}
	return out
}

// stampStart adds when the hub saw a turn start to its message.start
// payload, so a viewer that attaches later shows how long it runs.
func stampStart(payload json.RawMessage, at time.Time) json.RawMessage {
	var p map[string]any
	if json.Unmarshal(payload, &p) != nil || p == nil {
		p = map[string]any{}
	}
	p[hub.StartedAt] = at.UnixMilli()
	out, err := json.Marshal(p)
	if err != nil {
		return payload
	}
	return out
}

// replayTurn emits the events of the turn that ran when the hub
// subscribed, with what the turn's session.info events say about its
// input on its message.start. The prompt's text goes on it only when the
// snapshot's transcript does not show it already. ls.mu is held.
func (ls *live) replayTurn(tail []gateway.Event, msgs []json.RawMessage) {
	_, shown := hub.OpenTurnPrompt(msgs)
	inputs, texts := ls.inputs, ls.texts
	ls.inputs, ls.texts = map[string]gateway.PendingAdmission{}, map[string]string{}
	for _, ev := range tail {
		if ev.Type != gateway.InfoEvent {
			continue
		}
		var p gateway.InfoPayload
		if json.Unmarshal(ev.Payload, &p) == nil {
			for _, in := range p.Pending {
				ls.inputs[in.AdmissionID] = in
				ls.texts[in.AdmissionID] = in.Text
			}
		}
	}
	last := ls.gwSeq
	defer func() { ls.gwSeq = last }()
	stored := droppedReplies(tail, hub.TurnReplies(msgs))
	for i, ev := range tail {
		if stored[i] {
			continue
		}
		ls.gwSeq = min(ev.Seq, last) // each event's cursor is its own frame
		payload := ev.Payload
		if ev.Type == hub.KindMessageStart {
			ev.Payload = ls.startPayload(ev, !shown)
			if gateway.Producer(ls.inputs[ev.AdmissionID].InputID) != "" {
				ev.Payload = payload
			}
		}
		ls.emitAt(ev.Type, ls.trackTurn(ev), 0)
	}
	ls.inputs, ls.texts = inputs, texts
}

// setFences takes the fences a stale-fence refusal carries as they are.
// ls.mu is held.
func (ls *live) setFences(f gateway.Fences) {
	ls.revision = *f.Revision
	if f.ExecutionGeneration != nil {
		ls.generation = *f.ExecutionGeneration
	}
}

// fences records a newer revision and generation. ls.mu is held.
func (ls *live) fences(revision, generation *int64) {
	if revision != nil && *revision > ls.revision {
		ls.revision = *revision
	}
	if generation != nil && *generation > ls.generation {
		ls.generation = *generation
	}
}

// setPrompts replaces the pending prompts and announces each, so a prompt
// raised before the hub subscribed reaches its users too. A prompt the hub
// held that Hermes no longer lists is over without an answer (a restart of
// Hermes drops the threads that waited on it): it is settled as lost, so
// no card keeps buttons that cannot work. That holds only when the list is
// the word of the gateway that owns the prompt (see listing.owns): a list
// from a gateway that took over a carried turn may not hold the prompts
// the turn waits on yet, and a prompt it leaves out stays pending until a
// definitive signal (an answer, a prompt.lost, a stale-generation refusal
// or the turn's end under a newer generation). announce also sends a prompt the
// hub did not hold as an event, for viewers that stay attached through a
// resume and so get no snapshot. ls.mu is held.
func (ls *live) setPrompts(ps []gateway.Prompt, announce bool, from listing) {
	old := ls.prompts
	ls.prompts = map[string]gateway.Prompt{}
	for _, p := range ps {
		if p.Kind == gateway.PromptApproval || p.Kind == gateway.PromptClarify {
			ls.b.svc.vetLoginGrant(ls.b.cfg.ID, &p)
			ls.b.svc.vetPasskeyGrant(ls.b.cfg.ID, &p)
			ls.prompts[p.PromptID] = p
			ls.promptNotice(p)
			if _, known := old[p.PromptID]; announce && !known {
				ls.announcePrompt(p)
			}
		}
	}
	var lost []string
	for id, p := range old {
		if _, ok := ls.prompts[id]; ok {
			continue
		}
		if from.owns(p) {
			lost = append(lost, id)
		} else {
			ls.prompts[id] = p
		}
	}
	if len(lost) > 0 {
		slices.Sort(lost)
		ls.lostPrompts(lost)
	}
}

// listing says what a prompt list came from.
type listing struct {
	// sameEpoch: the list comes from the gateway process the hub followed
	// until now, so what it leaves out that process dropped.
	sameEpoch bool
	// running and generation are the snapshot's: a gateway that does not run
	// the turn and is on a newer generation than a prompt's cannot hold it.
	running    bool
	generation int64
}

// owns says whether leaving p out of the list is the owning gateway's word
// that p is over.
func (l listing) owns(p gateway.Prompt) bool {
	return l.sameEpoch || (!l.running && p.ExecutionGeneration < l.generation)
}

// announcePrompt sends a prompt as the request event Hermes sends for it.
// ls.mu is held.
func (ls *live) announcePrompt(p gateway.Prompt) {
	kind := hub.KindApprovalRequest
	if p.Kind == gateway.PromptClarify {
		kind = hub.KindClarifyRequest
	}
	data, err := json.Marshal(p)
	if err != nil {
		return
	}
	ls.emit(kind, data)
}

// lostPrompts settles prompts Hermes no longer lists and nobody answered.
// ls.mu is held.
func (ls *live) lostPrompts(ids []string) {
	ls.b.touchList()
	data, err := json.Marshal(struct {
		PromptIDs []string `json:"prompt_ids"`
	}{ids})
	if err == nil {
		ls.emit(hub.KindPromptLost, data)
	}
	ls.settle(true, ids...)
}

func approvalChoices(p *gateway.Prompt) {
	if p.Kind != gateway.PromptApproval || len(p.Choices) > 0 {
		return
	}
	switch {
	case p.LoginGrant != nil:
		p.Choices = []string{gateway.ChoiceOnce, gateway.ChoiceSession, gateway.ChoiceDevice, gateway.ChoiceDeny}
	default:
		p.Choices = []string{gateway.ChoiceOnce, gateway.ChoiceSession, gateway.ChoiceAlways, gateway.ChoiceDeny}
	}
}

// vetGrantCards vets both grant cards of a prompt and rewrites the event
// payload with what survived. ls.mu may be held.
func (s *Service) vetGrantCards(backendID string, p *gateway.Prompt, payload json.RawMessage) json.RawMessage {
	if s.vetLoginGrant(backendID, p) {
		payload = withLoginGrant(payload, p.LoginGrant)
	}
	if s.vetPasskeyGrant(backendID, p) {
		payload = withPasskeyGrant(payload, p.PasskeyGrant)
	}
	return payload
}

func promptInfo(p gateway.Prompt) hub.PromptInfo {
	str := func(s *string) string {
		if s == nil {
			return ""
		}
		return *s
	}
	return hub.PromptInfo{ID: p.PromptID, Kind: p.Kind, Choices: append([]string(nil), p.Choices...), Multi: p.MultiSelect,
		Command: str(p.Command), Description: str(p.Description), Subagent: str(p.Subagent), GrantSource: str(p.GrantSource), AlwaysExempt: str(p.AlwaysExempt), Scope: str(p.Scope), Rule: str(p.Rule), Reason: str(p.Reason), Question: str(p.Question), Timeout: p.Timeout,
		LoginGrant: loginGrantCard(p.LoginGrant), PasskeyGrant: passkeyGrantCard(p.PasskeyGrant)}
}

// promptNotice announces a pending prompt. ls.mu is held.
func (ls *live) promptNotice(p gateway.Prompt) {
	kind := hub.NoticeApproval
	if p.Kind == gateway.PromptClarify {
		kind = hub.NoticeQuestion
	}
	info := promptInfo(p)
	// The chat list says how many prompts a chat waits on.
	ls.b.touchList()
	ls.b.svc.notice(hub.Notice{Kind: kind, BackendID: ls.b.cfg.ID, SessionID: ls.id, Key: "prompt:" + ls.id + ":" + p.PromptID,
		Prompt: &info, Title: ls.title})
}

// settled forgets prompts that got an answer. ls.mu is held.
func (ls *live) settled(ids ...string) { ls.settle(false, ids...) }

// settle forgets prompts that got an answer or were cancelled. ls.mu is
// held.
func (ls *live) settle(cancelled bool, ids ...string) {
	var gone []string
	for _, id := range ids {
		if id != "" {
			p, ok := ls.prompts[id]
			delete(ls.prompts, id)
			gone = append(gone, id)
			if ok && p.Kind == gateway.PromptApproval {
				ls.settleOutcome(id, cancelled)
			}
		}
	}
	if len(gone) > 0 {
		ls.b.touchList()
		ls.b.svc.notice(hub.Notice{Kind: hub.NoticeSettled, BackendID: ls.b.cfg.ID, SessionID: ls.id, PromptIDs: gone,
			Cancelled: cancelled})
	}
}

// longTurn is how long a turn runs before its end is worth a notice.
const longTurn = 2 * time.Minute

// turnNotices tracks turns for notices: a long turn that ends, a turn that
// fails, and a tool an unattended run could not use. ls.mu is held.
func (ls *live) turnNotices(ev gateway.Event) {
	ls.noteCompacted(ev)
	switch ev.Type {
	case hub.KindMessageStart, hub.KindMessageComplete, "session.updated", hub.KindSessionDeleted:
		// The chat list shows whether a chat runs, its title and its time.
		ls.b.touchList()
	}
	switch ev.Type {
	case hub.KindMessageStart:
		if ls.turnStart.IsZero() {
			ls.turnStart = time.Now()
		}
	case hub.KindMessageComplete:
		ls.b.turnEnded(ls.id)
		var p struct {
			Status string `json:"status"`
		}
		_ = json.Unmarshal(ev.Payload, &p)
		key := ls.id + ":" + ls.epoch + ":" + strconv.FormatInt(ev.Seq, 10)
		n := hub.Notice{BackendID: ls.b.cfg.ID, SessionID: ls.id, Title: ls.title}
		switch {
		case p.Status == "error":
			n.Kind, n.Key, n.Detail = hub.NoticeFailure, "failed:"+key, "The turn ended with an error."
			ls.b.svc.notice(n)
		case p.Status != "interrupted" && !ls.turnStart.IsZero() && time.Since(ls.turnStart) >= longTurn:
			n.Kind, n.Key = hub.NoticeFinished, "finished:"+key
			ls.b.svc.notice(n)
		}
		ls.turnStart = time.Time{}
		ls.reviewEnded()
		ls.kickCommandsLocked()
	case hub.KindToolComplete:
		var p struct {
			Name       string `json:"name"`
			ResultText string `json:"result_text"`
			Summary    string `json:"summary"`
		}
		if json.Unmarshal(ev.Payload, &p) != nil || p.Name == "" {
			return
		}
		text := p.ResultText + "\n" + p.Summary
		if !strings.Contains(text, p.Name+" was not run: ") || !strings.Contains(text, noUserMarker) {
			return
		}
		ls.b.svc.notice(hub.Notice{Kind: hub.NoticeFailure, BackendID: ls.b.cfg.ID, SessionID: ls.id, Title: ls.title,
			Key:    "blocked:" + ls.id + ":" + ls.epoch + ":" + strconv.FormatInt(ev.Seq, 10),
			Detail: "An unattended run could not use " + p.Name + ": approval is required, given once with Always."})
	}
}

// noUserMarker is in the message talaria's browser tools give when
// they refuse a step that needs the user in a run with no user present
// (plugin/device/browser.py).
const noUserMarker = "no user is present in this run"

// apply passes one gateway frame to viewers once, in order. ls.mu is held.
func (ls *live) apply(ev gateway.Event) {
	if ev.Type == gateway.ReplayGapEvent {
		ls.b.log.Warn("gateway dropped the subscription, taking a new snapshot", "session", ls.id)
		ls.resnapshotLocked()
		return
	}
	if ev.ReplayEpoch != "" && ev.ReplayEpoch != ls.epoch {
		ls.b.log.Info("replay epoch changed", "session", ls.id)
		ls.epoch, ls.gwSeq = ev.ReplayEpoch, 0
	}
	if ls.seen(ev) {
		return
	}
	if ev.ExecutionGeneration != nil && *ev.ExecutionGeneration > ls.generation {
		ls.generation = *ev.ExecutionGeneration
	}
	ls.b.obs.observe(ls.id, ev.Type, ev.Payload, time.Now())
	switch ev.Type {
	case gateway.InfoEvent:
		if v := gateway.Vision(ev.Payload); v != nil {
			ls.vision = v
		}
		var p gateway.InfoPayload
		if json.Unmarshal(ev.Payload, &p) == nil {
			if p.Pending != nil {
				read := ls.newlyRead(p.Pending)
				ls.setInputs(p.Pending)
				for _, in := range read {
					ls.emitRead(in)
				}
				ls.kickCommandsLocked()
			}
			ls.fences(p.Revision, nil)
		}
	case gateway.UpdatedEvent:
		var p struct {
			gateway.MutateResult
			Title *string `json:"title"`
		}
		if json.Unmarshal(ev.Payload, &p) == nil {
			ls.fences(p.Revision, p.ExecutionGeneration)
			if p.Title != nil {
				ls.title = *p.Title
			}
		}
	case hub.KindMessageStart:
		ev.Payload = stampStart(ls.withText(ev), time.Now())
	case hub.KindThinkingDelta, "subagent.thinking":
		ev.Payload = plainThinking(ev.Payload)
	case hub.KindApprovalRequest, hub.KindClarifyRequest:
		var p gateway.Prompt
		if json.Unmarshal(ev.Payload, &p) == nil && p.PromptID != "" {
			switch {
			case ev.Type == hub.KindClarifyRequest:
				p.Kind = gateway.PromptClarify
			case p.Kind == "":
				p.Kind = gateway.PromptApproval
			}
			ev.Payload = ls.b.svc.vetGrantCards(ls.b.cfg.ID, &p, ev.Payload)
			ls.prompts[p.PromptID] = p
			ls.promptNotice(p)
			ls.gateApproval(p)
		}
	case "approval.settled", "clarify.settled":
		var p struct {
			PromptID string `json:"prompt_id"`
		}
		if json.Unmarshal(ev.Payload, &p) == nil {
			ls.settled(p.PromptID)
			if ev.Type == "clarify.settled" {
				ls.keepQuestion(ev.Payload)
			}
		}
	case "approval.cancelled":
		var p struct {
			RequestIDs []string `json:"request_ids"`
		}
		if json.Unmarshal(ev.Payload, &p) == nil {
			ls.settle(true, p.RequestIDs...)
		}
	}
	ev.Payload = ls.trackSettled(ev)
	ev.Payload = ls.trackTurn(ev)
	ls.trackProvider(ev)
	ls.trackModelAsk(ev)
	ls.turnNotices(ev)
	if text, ok := failedTurnText(ev); ok {
		ls.turnFailed(text)
	}
	if !ls.holdLate(&ev) {
		ls.emit(ev.Type, ev.Payload)
	}
	ls.trackOutcomes(ev)
	ls.wakeSubagents(ev)
}

// holdLate says whether ev is held back from viewers because the turn was
// joined late (see live.late): the deltas of the reply that was streaming
// when the hub subscribed are the rest of a reply without its start, and
// shown as a reply they cut a fenced block in two. Its whole text comes
// with the message.interim or message.complete that ends it; an interim
// then reads as not streamed, so viewers show its text. The first event
// that ends the reply, or that starts something else before any delta,
// ends the hold. ls.mu is held.
func (ls *live) holdLate(ev *gateway.Event) bool {
	if !ls.late {
		return false
	}
	switch ev.Type {
	case hub.KindMessageDelta:
		ls.lateHeld = true
		return true
	case hub.KindMessageInterim:
		ls.late = false
		if ls.lateHeld {
			ev.Payload = notStreamed(ev.Payload)
		}
	case hub.KindMessageStart, hub.KindMessageComplete, hub.KindToolStart, "tool.generating":
		ls.late = false
	case hub.KindReasoningDelta, hub.KindToolComplete:
		// Before any delta these start a new reply.
		ls.late = ls.lateHeld
	}
	return false
}

// notStreamed sets an interim's already_streamed to false.
func notStreamed(payload json.RawMessage) json.RawMessage {
	var p map[string]json.RawMessage
	if json.Unmarshal(payload, &p) != nil || p == nil {
		return payload
	}
	p["already_streamed"] = json.RawMessage("false")
	out, err := json.Marshal(p)
	if err != nil {
		return payload
	}
	return out
}

// emit records an event and sends it to viewers. ls.mu is held.
func (ls *live) emit(kind string, data json.RawMessage) {
	ls.emitAt(kind, data, time.Now().UnixMilli())
}

// emitAt is emit for an event that happened at the Unix millisecond at, or
// at 0 when its time is not known. ls.mu is held.
func (ls *live) emitAt(kind string, data json.RawMessage, at int64) {
	ls.seq++
	e := hub.Event{Seq: ls.seq, Kind: kind, Data: data, At: at, Cursor: ls.nextCursor()}
	if ask, _ := modelAskEvent(kind, data); ask {
		// Viewers present now get the question; one that attaches later
		// gets the pending record (askEvent), never a replay of it.
		ls.broadcast(e)
		return
	}
	ls.ring = append(ls.ring, e)
	if n := ls.b.svc.opts.RingSize; len(ls.ring) > n {
		ls.ring = append([]hub.Event(nil), ls.ring[len(ls.ring)-n/2:]...)
		ls.truncated = true
	}
	ls.broadcast(e)
	if ls.projection == nil && activityEvent(kind, data) {
		ls.b.activityKick(ls.id)
	}
}

// epochTag is a short tag of a replay epoch for cursors.
func epochTag(epoch string) string {
	if epoch == "" {
		return ""
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(epoch))
	return strconv.FormatUint(uint64(h.Sum32()), 36)
}

// nextCursor is the cursor of the next event the session emits: the
// gateway frame it reflects, and how many events before it reflect the
// same one. ls.mu is held.
func (ls *live) nextCursor() hub.Cursor {
	if ls.late || ls.epoch == "" {
		return hub.Cursor{}
	}
	c := hub.Cursor{Epoch: epochTag(ls.epoch), Seq: ls.gwSeq}
	if last := ls.lastCursor; last.Epoch == c.Epoch && last.Seq == c.Seq {
		c.Sub = last.Sub + 1
	}
	ls.lastCursor = c
	return c
}

// attachAfter adds a viewer that goes on after c, the cursor of the last
// event it got from another replica: the buffered events after c and the
// live ones, with no snapshot. ok is false when the buffer does not reach
// back to c; the caller attaches as for a fresh open then. Events up to c
// that arrive later are the caller's to drop (this replica may follow the
// stream a little behind the other).
func (ls *live) attachAfter(c hub.Cursor) (ch <-chan hub.Event, stop func(), ok bool) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	snap := ls.snapshot.Cursor
	if ls.snapshot.Kind != hub.KindSnapshot || snap.IsZero() || c.Epoch != snap.Epoch || snap.After(c) || ls.steeringLocked() {
		return nil, nil, false
	}
	start := 0
	reached := !ls.truncated
	for i, e := range ls.ring {
		if !e.Cursor.IsZero() && !e.Cursor.After(c) && e.Cursor.Epoch == c.Epoch {
			start, reached = i+1, true
		}
	}
	if !reached {
		return nil, nil, false
	}
	v := &viewer{ch: make(chan hub.Event, ls.b.svc.opts.ViewerBuffer+len(ls.ring)+1)}
	for _, e := range ls.ring[start:] {
		v.ch <- e
	}
	ls.viewers[v] = struct{}{}
	if ls.idleTimer != nil {
		ls.idleTimer.Stop()
		ls.idleTimer = nil
	}
	return v.ch, func() { ls.detach(v) }, true
}

// broadcast sends e to every viewer, dropping any that is full. ls.mu is held.
func (ls *live) broadcast(e hub.Event) {
	if ls.projection != nil {
		e.Seq = 0
		ls.projection = append(ls.projection, e)
		return
	}
	for v := range ls.viewers {
		if !v.offer(e) {
			ls.b.log.Warn("viewer too slow, dropping it", "session", ls.id)
			v.closed = true
			close(v.ch)
			delete(ls.viewers, v)
		}
	}
	if len(ls.viewers) == 0 {
		ls.idleLocked()
	}
}

func (ls *live) status(connected bool) {
	data := json.RawMessage(`{"connected":false}`)
	if connected {
		data = json.RawMessage(`{"connected":true}`)
	}
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.seq++
	ls.broadcast(hub.Event{Seq: ls.seq, Kind: hub.KindBackendStatus, Data: data})
}

// attach adds a viewer: the buffered events after sinceSeq when the
// buffer still has all of them, else the snapshot and everything after it,
// or a new snapshot when the buffer holds a finished turn the held one
// lacks.
// A fresh snapshot it starts outlives the request.
//
//nolint:contextcheck // see above
func (ls *live) attach(sinceSeq, parked int64) (<-chan hub.Event, func()) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	v := &viewer{ch: make(chan hub.Event, ls.b.svc.opts.ViewerBuffer+len(ls.ring)+1)}
	covered := sinceSeq >= ls.snapshot.Seq && sinceSeq <= ls.seq &&
		(!ls.truncated || len(ls.ring) == 0 || ls.ring[0].Seq <= sinceSeq+1)
	switch {
	case sinceSeq == hub.SinceNow && !ls.truncated:
		v.ch <- ls.snapshotWithPrompts()
		ls.send(v, ls.turnStartSeq())
	case covered:
		ls.send(v, sinceSeq)
	case ls.canReplayParked(parked):
		v.ch <- hub.Event{Seq: parked, Kind: "snapshot.same", Data: json.RawMessage(`{}`)}
		ls.send(v, parked)
	case ls.truncated, ls.turnStartSeq() > 0, ls.steeringLocked():
		// The held snapshot is older than finished turns in the buffer. A
		// viewer that opens fresh would draw the old transcript and then
		// every event of those turns one by one, with a render and a scroll
		// each: a warm replica sent megabytes and froze the page. A new
		// snapshot has the transcript as it is, and the buffer starts over.
		// The same holds for steers the running turn holds (steeringLocked).
		// Until it comes the viewer gets the held one to show at once: a
		// fresh snapshot waits for Hermes, a second on a big chat.
		if ls.snapshot.Kind == hub.KindSnapshot {
			held := ls.snapshotWithPrompts()
			v.ch <- hub.Event{Kind: hub.KindSnapshot, Data: withoutPending(held.Data), At: held.At, Provisional: true}
		}
		if len(ls.viewers) > 0 && !ls.pending && !ls.stale && alive(ls.cur) {
			ls.joinLocked(v)
		} else {
			ls.resnapshotLocked()
		}
	default:
		v.ch <- ls.snapshotWithPrompts()
		ls.send(v, 0)
	}
	if ask, ok := ls.askEvent(); ok && v.waiting == nil {
		v.ch <- ask
	}
	ls.viewers[v] = struct{}{}
	if ls.idleTimer != nil {
		ls.idleTimer.Stop()
		ls.idleTimer = nil
	}
	return v.ch, func() { ls.detach(v) }
}

// A parked page already drew the stream through seq. Replay only a small,
// contiguous suffix; a gap, a steer or a large backlog needs a fresh snapshot.
func (ls *live) canReplayParked(seq int64) bool {
	if seq <= 0 || seq < ls.snapshot.Seq || seq > ls.seq || ls.stale || ls.pending || ls.steeringLocked() {
		return false
	}
	const maxEvents = 128
	if ls.seq-seq > maxEvents {
		return false
	}
	// Without a missed turn end, normal attach already streams live events
	// and reconciles stored commands that may have no matching event.
	if ls.turnStartSeq() <= seq {
		return false
	}
	remaining := hub.HeadBytes
	want := ls.seq
	for i := len(ls.ring) - 1; i >= 0 && want > seq; i-- {
		e := ls.ring[i]
		remaining -= len(e.Data)
		if e.Seq != want || remaining < 0 || e.Kind == hub.KindInputRead || e.Kind == gateway.UpdatedEvent {
			return false
		}
		want--
	}
	return want == seq
}

// steeringLocked says whether Hermes holds messages handed to the running
// turn as steers. The turn stores each one where it reads it, after a tool
// result, and sends no event then: the held snapshot and the buffered
// events have no place for them, so a viewer that opens the chat drew them
// after the held rows and before the turn's events. A fresh snapshot has
// them where the turn put them. ls.mu is held.
func (ls *live) steeringLocked() bool {
	inputs := make([]gateway.PendingAdmission, 0, len(ls.inputs))
	for _, in := range ls.inputs {
		inputs = append(inputs, in)
	}
	turn := runningAdmission(inputs, ls.turnAdmission)
	for _, in := range inputs {
		if steering(in, turn) {
			return true
		}
	}
	return false
}

// keepQuestion keeps a subagent's question that Hermes settled, with its
// answer, for the chat's card after a reload (hub.QuestionLog). A chat's own
// question is in its transcript. A settled event with no outcome comes from
// a Hermes that does not say how the question ended: nothing to keep.
// ls.mu is held. The write to the store outlives the event that caused it.
//
//nolint:contextcheck // see above
func (ls *live) keepQuestion(payload json.RawMessage) {
	var p struct {
		PromptID string `json:"prompt_id"`
		Outcome  string `json:"outcome"`
		Subagent string `json:"subagent"`
	}
	if json.Unmarshal(payload, &p) != nil || p.PromptID == "" || p.Outcome == "" || p.Subagent == "" {
		return
	}
	for _, r := range ls.questions {
		if hub.QuestionID(r) == p.PromptID {
			return
		}
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(payload, &m) != nil {
		return
	}
	m["at"] = json.RawMessage(strconv.FormatInt(time.Now().UnixMilli(), 10))
	rec, err := json.Marshal(m)
	if err != nil {
		return
	}
	ls.questions = append(ls.questions, rec)
	if len(ls.questions) > hub.MaxQuestionLog {
		ls.questions = append([]json.RawMessage(nil), ls.questions[len(ls.questions)-hub.MaxQuestionLog:]...)
	}
	log := ls.b.svc.opts.Questions
	if log == nil {
		return
	}
	// A viewer may immediately reload on a different replica after seeing
	// clarify.settled. Persist before emitting that event, not in a goroutine.
	ctx, cancel := context.WithTimeout(context.Background(), answerTimeout)
	defer cancel()
	if err := log.AddQuestion(ctx, ls.b.cfg.ID, ls.id, rec, hub.MaxQuestionLog); err != nil {
		ls.b.log.Warn("Failed to keep a subagent's question", "session", ls.id, "error", err.Error())
	}
}

// mergeQuestions adds the questions the hub kept in its store to the ones
// this process saw, oldest first, once. ls.mu is held.
func (ls *live) mergeQuestions(saved []json.RawMessage) {
	if ls.questionsLoaded {
		return
	}
	ls.questionsLoaded = true
	have := map[string]bool{}
	for _, r := range ls.questions {
		have[hub.QuestionID(r)] = true
	}
	var merged []json.RawMessage
	for _, r := range saved {
		if id := hub.QuestionID(r); id != "" && !have[id] {
			merged = append(merged, r)
		}
	}
	ls.questions = append(merged, ls.questions...)
	if len(ls.questions) > hub.MaxQuestionLog {
		ls.questions = append([]json.RawMessage(nil), ls.questions[len(ls.questions)-hub.MaxQuestionLog:]...)
	}
}

// snapshotWithPrompts is the held snapshot with the prompts the hub holds
// now. The snapshot lists the prompts of when it was taken, and the buffer
// replays only the turn that runs, so an approval a subagent asked for in a
// turn that has ended (it waits on the chat, not on a turn) reached a new
// viewer through neither, while the chat list still showed the badge for
// it. ls.mu is held.
func (ls *live) snapshotWithPrompts() hub.Event {
	ev := ls.snapshot
	if ev.Kind != hub.KindSnapshot {
		return ev
	}
	ids := make([]string, 0, len(ls.prompts))
	for id := range ls.prompts {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	list := make([]gateway.Prompt, 0, len(ids))
	for _, id := range ids {
		list = append(list, ls.prompts[id])
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return ev
	}
	// A big chat's snapshot is megabytes: it is taken apart and put
	// together again once per snapshot and prompt list, not per viewer, so
	// opening a chat costs the hub no JSON work. The same bytes also let
	// the event stream keep what it made of them (see web).
	var qraw []byte
	if len(ls.questions) > 0 {
		var err error
		if qraw, err = json.Marshal(ls.questions); err != nil {
			qraw = nil
		}
	}
	var craw []byte
	if len(ls.cmds) > 0 {
		var err error
		if craw, err = json.Marshal(ls.cmds); err != nil {
			craw = nil
		}
	}
	if c := ls.withPrompts; c.ok && sameBytes(c.src, ev.Data) && bytes.Equal(c.prompts, raw) && bytes.Equal(c.questions, qraw) && bytes.Equal(c.commands, craw) {
		ev.Data = c.out
		return ev
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(ev.Data, &m) != nil || m == nil {
		return ev
	}
	m["prompts"] = raw
	var pend []json.RawMessage
	if m["pending"] != nil {
		_ = json.Unmarshal(m["pending"], &pend)
	}
	if praw, err := json.Marshal(withCommands(pend, ls.cmds)); err == nil {
		m["pending"] = praw
	}
	if qraw != nil {
		m["questions"] = qraw
	}
	data, err := json.Marshal(m)
	if err != nil {
		return ev
	}
	ls.withPrompts = promptedSnapshot{ok: true, src: ev.Data, prompts: raw, questions: qraw, commands: craw, out: data}
	ev.Data = data
	return ev
}

// promptedSnapshot is the last snapshotWithPrompts made: from src and the
// prompts list, out.
type promptedSnapshot struct {
	ok                      bool
	src, prompts, questions []byte
	commands                []byte
	out                     json.RawMessage
}

// sameBytes is whether a and b are the same slice of memory.
func sameBytes(a, b []byte) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// turnStartSeq is the seq of the last turn end in the buffer, so the
// events after it are the turn that runs now. ls.mu is held.
func (ls *live) turnStartSeq() int64 {
	for i := len(ls.ring) - 1; i >= 0; i-- {
		if ls.ring[i].Kind == hub.KindMessageComplete {
			return ls.ring[i].Seq
		}
	}
	return 0
}

// resnapshotLocked starts a fresh subscription; viewers get its snapshot.
// ls.mu is held. The new subscription outlives any request.
//
//nolint:contextcheck // see above
func (ls *live) resnapshotLocked() {
	if ls.stale {
		return
	}
	ls.stale = true
	ls.b.svc.background(func() {
		if _, err := ls.b.ensure(context.Background(), ls); err != nil {
			ls.b.log.Warn("re-snapshot", "session", ls.id, "error", err.Error())
		}
	})
}

// send queues the buffered events after sinceSeq. ls.mu is held.
func (ls *live) send(v *viewer, sinceSeq int64) {
	for _, e := range ls.ring {
		if e.Seq <= sinceSeq {
			continue
		}
		select {
		case v.ch <- e:
		default:
			return
		}
	}
}

func (ls *live) detach(v *viewer) {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if !v.closed {
		v.closed = true
		close(v.ch)
		delete(ls.viewers, v)
	}
	if len(ls.viewers) == 0 {
		ls.idleLocked()
	}
}

func (ls *live) idle() {
	ls.mu.Lock()
	defer ls.mu.Unlock()
	if len(ls.viewers) == 0 {
		ls.idleLocked()
	}
}

func (ls *live) idleLocked() {
	if ls.idleTimer != nil {
		return
	}
	ls.idleTimer = time.AfterFunc(ls.b.svc.opts.IdleDetach, func() {
		ls.mu.Lock()
		ls.idleTimer = nil
		ls.mu.Unlock()
		ls.b.detachIdle(ls)
	})
}

// plainThinking drops the decorative face Hermes puts in front of its
// thinking status ("(◔_◔) brainstorming...") and capitalizes the rest.
func plainThinking(payload json.RawMessage) json.RawMessage {
	var p map[string]any
	if json.Unmarshal(payload, &p) != nil {
		return payload
	}
	text, ok := p["text"].(string)
	if !ok {
		return payload
	}
	words := strings.Fields(text)
	for len(words) > 0 && !strings.ContainsFunc(words[0], isASCIIAlnum) {
		words = words[1:]
	}
	plain := strings.Join(words, " ")
	if r, n := utf8.DecodeRuneInString(plain); n > 0 {
		plain = string(unicode.ToUpper(r)) + plain[n:]
	}
	p["text"] = plain
	out, err := json.Marshal(p)
	if err != nil {
		return payload
	}
	return out
}

func isASCIIAlnum(r rune) bool {
	return r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r))
}

// droppedReplies says which of a running turn's events to replay are the
// text of a reply the snapshot's rows hold already (stored: their texts,
// as hub.SameText gives them): its message.delta events, and the
// message.interim that ends it. Replayed, they drew the reply a second
// time under the stored row.
func droppedReplies(tail []gateway.Event, stored []string) map[int]bool {
	drop := map[int]bool{}
	if len(stored) == 0 {
		return drop
	}
	var at []int
	var text strings.Builder
	flush := func(interim int) {
		same := hub.SameText(text.String())
		if interim >= 0 {
			var p struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(tail[interim].Payload, &p) == nil && same == "" {
				same = hub.SameText(p.Text)
			}
		}
		if same != "" && slices.Contains(stored, same) {
			for _, i := range at {
				drop[i] = true
			}
			if interim >= 0 {
				drop[interim] = true
			}
		}
		at = nil
		text.Reset()
	}
	for i, ev := range tail {
		switch ev.Type {
		case hub.KindMessageDelta:
			var p struct {
				Text string `json:"text"`
			}
			if json.Unmarshal(ev.Payload, &p) == nil {
				at = append(at, i)
				text.WriteString(p.Text)
			}
		case hub.KindMessageInterim:
			flush(i)
		case hub.KindMessageStart, hub.KindMessageComplete, hub.KindToolStart, "tool.generating", hub.KindToolComplete:
			flush(-1)
		}
	}
	flush(-1)
	return drop
}

// withoutPending is a held snapshot's data with its pending list emptied. A
// provisional snapshot is the chat as it was: the inputs it lists waiting
// may be gone (a Stop took them back into the message box), and a page that
// draws them keeps their bubbles when the fresh snapshot, which lacks them,
// replaces it. Only the top-level keys are parsed, not the rows.
func withoutPending(data json.RawMessage) json.RawMessage {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return data
	}
	if _, ok := top["pending"]; !ok {
		return data
	}
	top["pending"] = json.RawMessage(`[]`)
	out, err := json.Marshal(top)
	if err != nil {
		return data
	}
	return out
}

// noteCompacted remembers when Hermes says it compacted the chat's context,
// so a /compress queued before it resolves as already done. ls.mu is held.
func (ls *live) noteCompacted(ev gateway.Event) {
	if ev.Type != "status.update" {
		return
	}
	var p struct {
		Kind string `json:"kind"`
	}
	if json.Unmarshal(ev.Payload, &p) == nil && p.Kind == "compacted" {
		ls.compactedAt = time.Now()
	}
}

// sentFence is the fences a named request first went out with.
type sentFence struct {
	id         string
	revision   int64
	generation int64
}

// maxSentFences bounds how many named requests of a session keep their fences.
const maxSentFences = 32

// fencesFor returns the fences a send of request id carries: those of its first send when it has one, else the
// session's current ones, which it then keeps. ls.mu is held.
func (ls *live) fencesFor(id string) (revision, generation int64) {
	if id == "" {
		return ls.revision, ls.generation
	}
	for _, f := range ls.sentFences {
		if f.id == id {
			return f.revision, f.generation
		}
	}
	ls.sentFences = append(ls.sentFences, sentFence{id: id, revision: ls.revision, generation: ls.generation})
	if len(ls.sentFences) > maxSentFences {
		ls.sentFences = ls.sentFences[len(ls.sentFences)-maxSentFences:]
	}
	return ls.revision, ls.generation
}

// forgetFences drops the fences kept for request id. ls.mu is held.
func (ls *live) forgetFences(id string) {
	ls.sentFences = slices.DeleteFunc(ls.sentFences, func(f sentFence) bool { return f.id == id })
}
