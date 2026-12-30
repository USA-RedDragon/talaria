package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

var (
	// errAgentHeld is a chat whose messages the hub holds for a
	// restarting backend.
	errAgentHeld = errors.New("hermes is restarting; send the message again in a minute")
)

// SessionsOf lists one backend's sessions without a user check. It is for
// the hub's own agent messages, which never come from a user. It has every
// chat Hermes has, not only the newest page: scheduled runs fill that page,
// and an agent must find an old pinned chat as the sidebar does. The newest
// page's rows win, since they carry what runs now; the deep read adds the
// rest, waiting at most agentDeepWait for it when the hub has no copy yet.
func (s *Service) SessionsOf(ctx context.Context, backendID string) ([]hub.Session, error) {
	return s.SessionsUntil(ctx, backendID, nil)
}

func (s *Service) SessionsUntil(ctx context.Context, backendID string, enough func([]hub.Session) bool) ([]hub.Session, error) {
	b, ok := s.backends[backendID]
	if !ok {
		return nil, hub.ErrUnknownBackend
	}
	list, err := b.list(ctx)
	if err != nil {
		return nil, err
	}
	if enough != nil && enough(list) {
		return list, nil
	}
	dctx, cancel := context.WithTimeout(ctx, agentDeepWait)
	defer cancel()
	deep, _ := b.deepList(dctx)
	have := make(map[string]bool, len(list))
	for _, x := range list {
		have[x.ID] = true
	}
	for _, x := range deep {
		if !have[x.ID] {
			have[x.ID] = true
			list = append(list, x)
		}
	}
	return list, nil
}

// agentDeepWait is how long an agent's list waits for a first deep read.
const agentDeepWait = 10 * time.Second

// SubmitAgent sends an agent message as the next input of a session, under
// the submission ID id, without a user check. It refuses while the
// session has held prompts, so it never passes a user's message. The
// target's approval mode does not matter: the user's own agents may always
// message each other, yolo chats included.
//
// With steer, a message that waits behind a running turn is handed to that
// turn as Hermes's steer, as a user's message typed mid-turn is: it
// reaches the model with the turn's next tool result. The answer says what
// happened: hub.AgentSubmitStarted (the session was idle and runs it),
// hub.AgentSubmitSteered or hub.AgentSubmitQueued (it waits for the turn
// to end: no steer was asked for, or Hermes refused it, which leaves the
// input queued).
func (s *Service) SubmitAgent(ctx context.Context, backendID, sessionID, id, text string, steer bool) (string, error) {
	b, ok := s.backends[backendID]
	if !ok {
		return "", hub.ErrUnknownBackend
	}
	receipt, err := s.submitAgent(ctx, b, sessionID, id, text, agentMessageKind)
	if err != nil {
		return "", err
	}
	switch {
	case receipt.Status == gateway.AdmissionStarted:
		return hub.AgentSubmitStarted, nil
	case steer && receipt.Status == gateway.AdmissionQueued && b.steerOrFind(context.WithoutCancel(ctx), sessionID, receipt):
		return hub.AgentSubmitSteered, nil
	}
	return hub.AgentSubmitQueued, nil
}

func (s *Service) SubmitAlert(ctx context.Context, backendID, sessionID, id, text string, wake bool) error {
	b, ok := s.backends[backendID]
	if !ok {
		return hub.ErrUnknownBackend
	}
	kind := "alert_queue"
	if wake {
		kind = "alert_notice"
	}
	receipt, err := s.submitAgent(ctx, b, sessionID, "hermes-hub-alert-"+id, text, kind)
	if err != nil {
		return err
	}
	if wake && receipt.Status == gateway.AdmissionQueued {
		b.steerOrFind(ctx, sessionID, receipt)
	}
	return nil
}

// agentMessageKind is the injected kind of another agent's message.
const agentMessageKind = "agent_message"

// submitAgent is SubmitAgent's prompt.submit, with the session's gate
// held; the steer waits until the gate is free again, as a user's does.
// kind is the injected kind Hermes records on the row, so it never reads
// as the user's own message.
func (s *Service) submitAgent(ctx context.Context, b *backend, sessionID, id, text, kind string) (gateway.Receipt, error) {
	release := b.gate(sessionID)
	defer release()
	if b.heldCount(sessionID) > 0 {
		return gateway.Receipt{}, errAgentHeld
	}
	ctx = context.WithValue(ctx, inputResumeKey{}, true)
	ls, err := b.session(ctx, sessionID)
	if err != nil {
		return gateway.Receipt{}, refusal(err)
	}
	defer ls.unpin()
	var receipt gateway.Receipt
	params := gateway.SubmitParams{SessionID: ls.id, Text: text, SubmissionID: id, InjectedKind: kind}
	err = b.call(ctx, ls, gateway.MethodPromptSubmit, params, &receipt)
	var r *gateway.RPCError
	if kind == agentMessageKind && errors.As(err, &r) && r.Message == gateway.ReasonInvalidParams && strings.Contains(string(r.Data), "injected_kind") {
		// A Hermes from before row authorship: its submission ID still marks the message.
		params.InjectedKind = ""
		err = b.call(ctx, ls, gateway.MethodPromptSubmit, params, &receipt)
	}
	if err != nil {
		return gateway.Receipt{}, err
	}
	return receipt, nil
}

// defaultDeepFor is how long a deep read of a backend's chats is reused, and
// defaultDeepRetry how long after a failed one the hub leaves Hermes alone.
const (
	defaultDeepFor   = 30 * time.Second
	defaultDeepRetry = 15 * time.Second
)

// errDeepStale comes with a deep read older than Options.DeepFor, served
// while a new one runs: it may lack chats Hermes has.
var errDeepStale = errors.New("the hub's last deep read of the chats is being read again")

// deepList is the backend's chats as far back as Hermes goes, for finding
// chats that the newest page lacks. It is read at most once per
// Options.DeepFor. A caller never waits on a read when the hub has an older
// good one (in memory, or in the store after a restart): it gets that at
// once and the read goes on in the background, detached from the caller, so
// a Hermes too busy to list 20000 chats does not empty the sidebar of its
// pinned ones, and a caller that gives up leaves no failure behind. A read
// that failed is not repeated within Options.DeepRetry; its error comes
// back with the last good read, so the caller knows the list may lack
// chats Hermes has.
func (b *backend) deepList(ctx context.Context) ([]hub.Session, error) {
	waited := false
	for {
		b.deepMu.Lock()
		if b.deep != nil && time.Since(b.deepAt) < b.svc.opts.DeepFor {
			defer b.deepMu.Unlock()
			return b.deep, nil
		}
		if b.deepErr != nil && time.Since(b.deepErrAt) < b.svc.opts.DeepRetry {
			defer b.deepMu.Unlock()
			return b.staleDeep(ctx), b.deepErr
		}
		stale := b.staleDeep(ctx)
		if stale != nil && waited {
			b.deepMu.Unlock()
			return stale, errDeepStale
		}
		if b.deepRead == nil {
			b.deepRead = &deepCall{done: make(chan struct{})}
			go b.readDeep(ctx, b.deepRead)
		}
		call := b.deepRead
		b.deepMu.Unlock()
		// Wait for the read, as long as the caller does and, with an older
		// read to show, no longer than a page waits for a list.
		var fast <-chan time.Time
		if stale != nil {
			fast = time.After(b.svc.opts.ListFast)
		}
		select {
		case <-call.done:
			// The read this caller waited for is its answer, however old it
			// is by now: asking again could never end on a loaded machine.
			if call.err == nil {
				return call.list, nil
			}
		case <-fast:
			waited = true
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// deepCall is one deep read in flight; list and err are set before done closes.
type deepCall struct {
	done chan struct{}
	list []hub.Session
	err  error
}

// readDeep is the read behind deepList, on a context of its own.
func (b *backend) readDeep(ctx context.Context, call *deepCall) {
	list, err := b.listN(context.WithoutCancel(ctx), deepPage)
	b.deepMu.Lock()
	defer b.deepMu.Unlock()
	defer close(call.done)
	call.list, call.err = list, err
	b.deepRead = nil
	if err != nil {
		b.deepErr, b.deepErrAt = err, time.Now()
		return
	}
	now := time.Now()
	b.deep, b.deepAt, b.deepErr = list, now, nil
	if data, err := json.Marshal(list); err == nil && !bytes.Equal(data, b.deepSaved) {
		b.deepSaved = data
		b.saveView(hub.ViewDeepKey, data, now)
	}
}

// errNoIDLookup is a Hermes that refuses session.list's session_ids.
var errNoIDLookup = errors.New("hermes has no lookup of chats by id")

// idsOf is the session IDs of refs on one backend.
func idsOf(refs []hub.SessionRef, backendID string) []string {
	var ids []string
	for _, r := range refs {
		if r.BackendID == backendID && !slices.Contains(ids, r.SessionID) {
			ids = append(ids, r.SessionID)
		}
	}
	return ids
}

// older is the backend's chats that may include ids, whichever way Hermes
// finds them: by id when it can, else by the deep read.
func (b *backend) older(ctx context.Context, ids []string) ([]hub.Session, error) {
	if !b.noIDLookup.Load() {
		list, err := b.lookupByID(ctx, ids)
		if !errors.Is(err, errNoIDLookup) {
			if err != nil {
				// The deep read of an earlier hub (or run) may know chats the lookup does not yet.
				list = b.fillFromDeep(ctx, list, ids)
			}
			return list, err
		}
	}
	return b.deepList(ctx)
}

// olderCall is one lookup by id in flight.
type olderCall struct{ done chan struct{} }

// lookupByID reads the chats named by ids with one cheap session.list each
// 100, not the whole history: a Hermes listing 20000 chats for every sidebar
// refresh stalls, and the hub gave up on it and lost the pins. It is read at
// most once per Options.DeepFor for the same ids. A caller that has chats
// from an earlier lookup (in memory, or the store after a restart) for
// every id never waits on Hermes: it gets them at once and the lookup goes
// on in the background on a context of its own, so neither a stalled
// Hermes nor a caller that gives up costs the sidebar its pinned chats.
// When a lookup fails, or failed within Options.DeepRetry, the chats of the
// last good one come back with the error.
func (b *backend) lookupByID(ctx context.Context, ids []string) ([]hub.Session, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	waited := false
	freshFor := b.svc.opts.DeepFor
	if b.pushing() {
		// Hermes pushes a change to any of them, which reads it again by id.
		freshFor = max(freshFor, pushOlderFor)
	}
	for {
		b.olderMu.Lock()
		if !b.olderStored {
			b.olderStored = true
			b.staleOlder(ctx, nil)
		}
		if b.noIDLookup.Load() {
			b.olderMu.Unlock()
			return nil, errNoIDLookup
		}
		have := !slices.ContainsFunc(ids, func(id string) bool {
			_, found := b.olderFound[id]
			return !found && !b.olderAsked[id]
		})
		if time.Since(b.olderAt) < freshFor && !slices.ContainsFunc(ids, func(id string) bool { return !b.olderAsked[id] }) {
			out := b.olderOf(ids)
			b.olderMu.Unlock()
			return out, nil
		}
		if b.olderErr != nil && time.Since(b.olderErrAt) < b.svc.opts.DeepRetry {
			out, err := b.olderOf(ids), b.olderErr
			b.olderMu.Unlock()
			return out, err
		}
		r := b.olderRead
		if r == nil {
			r = &olderCall{done: make(chan struct{})}
			b.olderRead = r
			go b.readOlder(ctx, r, ids)
		}
		if have && waited {
			out := b.olderOf(ids)
			b.olderMu.Unlock()
			return out, nil
		}
		b.olderMu.Unlock()
		// Wait for the lookup, as long as the caller does and, with chats
		// from an earlier one to show, no longer than a page waits for a list.
		var fast <-chan time.Time
		if have {
			fast = time.After(b.svc.opts.ListFast)
		}
		select {
		case <-r.done:
		case <-fast:
			waited = true
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// readOlder is the read behind lookupByID, on a context of its own.
func (b *backend) readOlder(ctx context.Context, r *olderCall, ids []string) {
	var lists []gateway.ListParams
	for chunk := range slices.Chunk(ids, gateway.MaxSessionIDs) {
		lists = append(lists, gateway.ListParams{Scope: gateway.ScopeStored, Limit: len(chunk), Picker: true, SessionIDs: chunk})
	}
	// A chat that is open is in the live list, not the stored one.
	lists = append(lists, gateway.ListParams{Scope: gateway.ScopeLive, Limit: listPage * 5, IncludeHidden: true, Picker: true},
		gateway.ListParams{Scope: gateway.ScopeLive, Limit: listPage * 5, Picker: true})
	got, err := b.listWith(context.WithoutCancel(ctx), lists)
	b.olderMu.Lock()
	defer b.olderMu.Unlock()
	defer close(r.done)
	b.olderRead = nil
	var rerr *gateway.RPCError
	switch {
	case errors.As(err, &rerr) && rerr.Message == gateway.ReasonInvalidParams:
		b.noIDLookup.Store(true)
		return
	case err != nil:
		b.olderErr, b.olderErrAt = err, time.Now()
		return
	}
	now := time.Now()
	// staleOlder may have made olderFound from the store's copy already, so
	// each map is checked on its own.
	if b.olderFound == nil {
		b.olderFound = map[string]hub.Session{}
	}
	if b.olderAsked == nil {
		b.olderAsked = map[string]bool{}
	}
	for _, id := range ids {
		delete(b.olderFound, id)
		b.olderAsked[id] = true
	}
	for _, x := range got {
		if slices.Contains(ids, x.ID) {
			b.olderFound[x.ID] = x
		}
	}
	b.olderAt, b.olderErr = now, nil
	all := slices.Collect(maps.Values(b.olderFound))
	slices.SortFunc(all, func(x, y hub.Session) int { return strings.Compare(x.ID, y.ID) })
	if data, err := json.Marshal(all); err == nil && !bytes.Equal(data, b.olderSaved) {
		b.olderSaved = data
		b.saveView(hub.ViewOlderKey, data, now)
	}
}

// olderOf is the chats among ids that the last lookup found. Called with
// olderMu held.
func (b *backend) olderOf(ids []string) []hub.Session {
	var out []hub.Session
	for _, id := range ids {
		if x, ok := b.olderFound[id]; ok {
			out = append(out, x)
		}
	}
	return out
}

// fillFromDeep adds to list the chats among ids that the last good deep
// read, from memory or the store, has and list lacks.
func (b *backend) fillFromDeep(ctx context.Context, list []hub.Session, ids []string) []hub.Session {
	b.deepMu.Lock()
	deep := b.staleDeep(ctx)
	b.deepMu.Unlock()
	for _, x := range deep {
		if slices.Contains(ids, x.ID) && !slices.ContainsFunc(list, func(y hub.Session) bool { return y.ID == x.ID }) {
			list = append(list, x)
		}
	}
	return list
}

// staleOlder is olderOf with the store's copy added for chats this replica
// never looked up (after a restart). Called with olderMu held.
func (b *backend) staleOlder(ctx context.Context, ids []string) []hub.Session {
	if data, _, ok := b.storedView(ctx, hub.ViewOlderKey); ok {
		var got []hub.Session
		if json.Unmarshal(data, &got) == nil {
			if b.olderFound == nil {
				b.olderFound = map[string]hub.Session{}
			}
			for _, x := range got {
				if _, have := b.olderFound[x.ID]; !have {
					b.olderFound[x.ID] = x
				}
			}
		}
	}
	return b.olderOf(ids)
}

// staleDeep is the last good deep read, however old: the one in memory, or
// the newer of it and the store's copy. Called with deepMu held.
func (b *backend) staleDeep(ctx context.Context) []hub.Session {
	list, at := b.deep, b.deepAt
	if list != nil && time.Since(at) < 5*b.svc.opts.DeepFor {
		return list
	}
	if data, sat, ok := b.storedView(ctx, hub.ViewDeepKey); ok && (list == nil || sat.After(at)) {
		var got []hub.Session
		if json.Unmarshal(data, &got) == nil {
			list, b.deep, b.deepAt = got, got, sat
		}
	}
	return list
}

// FindSessions returns the listed chats among refs that the user may see,
// reading each backend as far back as Hermes goes. The chat list uses it
// for the chats that its newest page lacks: pinned ones and the one that is
// open. A chat Hermes does not have, or a backend that cannot be read, is
// left out. When a backend cannot be read as far back as Hermes goes, the
// chats found on the others come back with an error saying so, so the
// caller does not take the missing ones for deleted.
func (s *Service) FindSessions(ctx context.Context, user string, refs []hub.SessionRef) ([]hub.Session, error) {
	bs, err := s.Backends(ctx, user)
	if err != nil {
		return nil, err
	}
	want := map[hub.SessionRef]bool{}
	for _, r := range refs {
		want[r] = true
	}
	var (
		mu  sync.Mutex
		out []hub.Session
		bad []error
		wg  sync.WaitGroup
	)
	for _, hb := range bs {
		b := s.backends[hb.ID]
		if !slices.ContainsFunc(refs, func(r hub.SessionRef) bool { return r.BackendID == hb.ID }) {
			continue
		}
		wg.Go(func() {
			list, err := b.older(ctx, idsOf(refs, hb.ID))
			if err != nil {
				b.log.Warn("older chats", "error", err.Error(), "from_last_read", len(list))
				mu.Lock()
				bad = append(bad, fmt.Errorf("backend %s: %w", hb.ID, err))
				mu.Unlock()
			}
			mu.Lock()
			defer mu.Unlock()
			for _, x := range list {
				if want[hub.SessionRef{BackendID: x.BackendID, SessionID: x.ID}] {
					out = append(out, x)
				}
			}
		})
	}
	wg.Wait()
	return out, errors.Join(bad...)
}
