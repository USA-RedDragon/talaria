package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

// SetPasskeyGrants makes g sign the passkey grants that cards ask for and
// name the computers on them. Without it such a card cannot be answered
// with a grant.
func (s *Service) SetPasskeyGrants(g hub.PasskeyGrants) { s.passkeyGrants.Store(&g) }

func (s *Service) passkeyGranter() hub.PasskeyGrants {
	if g := s.passkeyGrants.Load(); g != nil {
		return *g
	}
	return nil
}

// vetPasskeyGrant makes the passkey grant part of a prompt safe to show:
// only an approval carries one, and the computer has the hub's own name,
// not the pod's. ls.mu may be held.
func (s *Service) vetPasskeyGrant(backendID string, p *gateway.Prompt) bool {
	approvalChoices(p)
	g := p.PasskeyGrant
	if g == nil {
		return false
	}
	if p.Kind != gateway.PromptApproval {
		p.PasskeyGrant = nil
		return true
	}
	v := &gateway.PasskeyGrant{DeviceID: truncateRunes(g.DeviceID, 64), RpID: truncateRunes(g.RpID, 253),
		Origin: truncateRunes(g.Origin, 512), RpName: truncateRunes(g.RpName, 120), Account: truncateRunes(g.Account, 120), JobID: truncateRunes(g.JobID, 64)}
	if !passkeygrant.ValidRpID(v.RpID) || !passkeygrant.ValidOrigin(v.Origin, false) || passkeygrant.OriginHost(v.Origin) != v.RpID {
		p.PasskeyGrant = nil
		return true
	}
	if gr := s.passkeyGranter(); gr != nil && v.DeviceID != "" {
		v.DeviceName = gr.ComputerName(backendID, v.DeviceID)
	} else {
		v.DeviceName = g.DeviceName
	}
	p.PasskeyGrant = v
	return true
}

// withPasskeyGrant puts g in the passkey_grant field of an approval event's
// payload, or takes the field out when g is nil, and keeps every other field
// as it is.
func withPasskeyGrant(payload json.RawMessage, g *gateway.PasskeyGrant) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(payload, &m) != nil {
		return payload
	}
	if g == nil {
		delete(m, "passkey_grant")
	} else {
		raw, err := json.Marshal(g)
		if err != nil {
			return payload
		}
		m["passkey_grant"] = raw
	}
	out, err := json.Marshal(m)
	if err != nil {
		return payload
	}
	return out
}

func passkeyGrantCard(g *gateway.PasskeyGrant) *hub.PasskeyGrantCard {
	if g == nil {
		return nil
	}
	return &hub.PasskeyGrantCard{DeviceID: g.DeviceID, DeviceName: g.DeviceName, RpID: g.RpID,
		Origin: g.Origin, RpName: g.RpName, Account: g.Account, JobID: g.JobID}
}

// freshAuthTime is the Authentik sign-in time an answer can carry: the web
// session's sign-in time when it is still fresh, 0 otherwise. Only a fresh
// sign-in verifies the approval, so ceremonies under it may set the
// user-verified flag.
func freshAuthTime(ctx context.Context, now time.Time) int64 {
	at := hub.AnsweredAt(ctx)
	if at == 0 || at > now.Unix() || now.Unix()-at > int64(passkeygrant.AuthFreshWindow/time.Second) {
		return 0
	}
	return at
}

// authTimeOf is the auth time a card's answer signs: none when the person
// chose to approve without verification.
func authTimeOf(ctx context.Context, a hub.Answer, now time.Time) int64 {
	if a.Unverified {
		return 0
	}
	return freshAuthTime(ctx, now)
}

// answerPasskeyGrant checks an answer to a passkey grant card and, for a
// choice that allows, signs the grant and has the computer take it. It
// returns before anything reaches Hermes, so a card whose grant failed
// stays open. ls.title is read under ls.mu.
func (s *Service) answerPasskeyGrant(ctx context.Context, user, backendID, sessionID, title string, p gateway.Prompt, a hub.Answer) error {
	g := p.PasskeyGrant
	switch a.Choice {
	case hub.ChoiceDeny:
		return nil
	case hub.ChoiceOnce, hub.ChoiceSession, hub.ChoiceDevice:
	default:
		return fmt.Errorf("%w: this approval does not offer %q", hub.ErrBadValue, a.Choice)
	}
	if !passkeygrant.ValidRpID(g.RpID) || !passkeygrant.ValidOrigin(g.Origin, false) ||
		passkeygrant.OriginHost(g.Origin) != g.RpID {
		return fmt.Errorf("%w: that is not a site Talaria can hold a passkey for", hub.ErrBadValue)
	}
	via, ok := grantVia(ctx)
	if !ok {
		return fmt.Errorf("%w: only the hub's page or its Telegram bot can allow a passkey", hub.ErrForbidden)
	}
	gr := s.passkeyGranter()
	if gr == nil {
		return fmt.Errorf("%w: this hub does not keep passkey grants. Turn computers on in the hub's config", hub.ErrBadValue)
	}
	req := hub.PasskeyGrantRequest{User: user, BackendID: backendID, DeviceID: g.DeviceID, RpID: g.RpID,
		Origin: g.Origin, Scope: grantScope(a.Choice, g.JobID), SessionID: sessionID,
		ChatTitle: strings.TrimSpace(title), Via: via, AuthTime: authTimeOf(ctx, a, time.Now())}
	if req.Scope == passkeygrant.ScopeJob {
		req.JobID = g.JobID
	}
	return gr.GrantPasskey(ctx, req)
}
