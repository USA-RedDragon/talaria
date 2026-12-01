package service

import (
	"context"
	"errors"
	"fmt"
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
// the hub's own agent messages, which never come from a user.
func (s *Service) SessionsOf(ctx context.Context, backendID string) ([]hub.Session, error) {
	b, ok := s.backends[backendID]
	if !ok {
		return nil, hub.ErrUnknownBackend
	}
	return b.list(ctx)
}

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

// deepFor is how long a deep read of a backend's chats is reused.
const deepFor = 30 * time.Second

// deepList is the backend's chats as far back as Hermes goes, for finding
// chats that the newest page lacks. It is read at most once per deepFor,
// by one caller at a time.
func (b *backend) deepList(ctx context.Context) ([]hub.Session, error) {
	b.deepMu.Lock()
	defer b.deepMu.Unlock()
	if b.deep != nil && time.Since(b.deepAt) < deepFor {
		return b.deep, nil
	}
	list, err := b.listN(ctx, deepPage)
	if err != nil {
		return nil, err
	}
	b.deep, b.deepAt = list, time.Now()
	return list, nil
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
			list, err := b.deepList(ctx)
			if err != nil {
				b.log.Warn("deep list", "error", err.Error())
				mu.Lock()
				bad = append(bad, fmt.Errorf("backend %s: %w", hb.ID, err))
				mu.Unlock()
				return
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
