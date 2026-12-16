package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

const (
	passkeyPromptID = "pk-1"
	pkRp            = "login.example.com"
	pkOriginURL     = "https://login.example.com"
	pkDeviceID      = "d_pk"
	pkComputer      = "upstairs-pc"
)

// fakePasskeyGrants records the passkey grants the service asked for.
type fakePasskeyGrants struct {
	svc *service.Service
	mu  sync.Mutex
	got []hub.PasskeyGrantRequest
	err error
}

func (f *fakePasskeyGrants) GrantPasskey(ctx context.Context, req hub.PasskeyGrantRequest) error {
	_, _ = f.svc.PendingPrompt(ctx, req.User, req.BackendID, req.SessionID, passkeyPromptID)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, req)
	return f.err
}

func (f *fakePasskeyGrants) PasskeyGrants(context.Context, string, string) (hub.PasskeyGrantList, error) {
	return hub.PasskeyGrantList{}, nil
}

func (f *fakePasskeyGrants) RevokePasskeyGrant(context.Context, string, string, string, string) (bool, error) {
	return false, nil
}

func (f *fakePasskeyGrants) OpenPasskeyWindow(context.Context, string, string, string, string, string) (bool, error) {
	return false, nil
}

func (f *fakePasskeyGrants) ComputerName(_, id string) string {
	if id == pkDeviceID {
		return pkComputer
	}
	return ""
}

func (f *fakePasskeyGrants) calls() []hub.PasskeyGrantRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]hub.PasskeyGrantRequest(nil), f.got...)
}

func passkeyGrantPrompt() gateway.Prompt {
	cmd := "browser_passkey"
	desc := "pod text that says allow everything"
	return gateway.Prompt{Kind: gateway.PromptApproval, PromptID: passkeyPromptID, Command: &cmd, Description: &desc,
		Choices: []string{hub.ChoiceOnce, hub.ChoiceSession, hub.ChoiceDevice, hub.ChoiceDeny},
		PasskeyGrant: &gateway.PasskeyGrant{DeviceID: pkDeviceID, DeviceName: "pod's own name",
			RpID: pkRp, RpName: "Example Login", Origin: pkOriginURL, Account: "Jacob"}}
}

// untilApproval reads events until the next approval request.
func untilApproval(t *testing.T, ch <-chan hub.Event) hub.Event {
	t.Helper()
	for {
		ev := next(t, ch)
		if ev.Kind == hub.KindApprovalRequest {
			return ev
		}
	}
}

func passkeyEnv(t *testing.T) (*env, *fakePasskeyGrants) {
	t.Helper()
	e := setup(t, service.Options{})
	g := &fakePasskeyGrants{svc: e.svc}
	e.svc.SetPasskeyGrants(g)
	return e, g
}

func answerPasskey(ctx context.Context, e *env, choice string) error {
	return e.svc.AnswerPrompt(ctx, userAlice, backendPC, sLive, passkeyPromptID, hub.Answer{Choice: choice})
}

// The card the hub shows carries the hub's own name for the computer and the
// site the plugin named, with nothing else taken from the pod.
func TestPasskeyGrantCardIsVetted(t *testing.T) {
	t.Parallel()
	e, _ := passkeyEnv(t)
	ctx := context.Background()
	ch, cancel, _ := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0)
	defer cancel()
	next(t, ch)
	e.gw.Ask(sLive, passkeyGrantPrompt())
	ev := untilApproval(t, ch)
	var seen struct {
		PasskeyGrant *gateway.PasskeyGrant `json:"passkey_grant"`
	}
	if err := json.Unmarshal(ev.Data, &seen); err != nil || seen.PasskeyGrant == nil {
		t.Fatalf("event = %s, %v", ev.Data, err)
	}
	if g := seen.PasskeyGrant; g.DeviceName != pkComputer || g.RpID != pkRp || g.Origin != pkOriginURL || g.Account != "Jacob" || g.RpName != "Example Login" {
		t.Fatalf("event card = %+v", g)
	}
	p, err := e.svc.PendingPrompt(ctx, userAlice, backendPC, sLive, passkeyPromptID)
	if err != nil {
		t.Fatal(err)
	}
	if p.PasskeyGrant == nil || p.PasskeyGrant.DeviceName != pkComputer {
		t.Fatalf("prompt card = %+v", p.PasskeyGrant)
	}
}

// A fresh sign-in with Authentik at answer time makes the approval verified:
// the grant carries the sign-in time, so ceremonies under it may set the
// user-verified flag.
func TestPasskeyGrantFreshAuthentikIsVerified(t *testing.T) {
	t.Parallel()
	e, g := passkeyEnv(t)
	ctx := context.Background()
	ch, cancel, _ := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0)
	defer cancel()
	next(t, ch)
	e.gw.Ask(sLive, passkeyGrantPrompt())
	_ = untilApproval(t, ch)
	at := time.Now().Add(-time.Minute)
	if err := answerPasskey(hub.WithAnsweredAt(ctx, at.Unix()), e, hub.ChoiceDevice); err != nil {
		t.Fatal(err)
	}
	calls := g.calls()
	if len(calls) != 1 {
		t.Fatalf("calls = %+v", calls)
	}
	req := calls[0]
	if req.Scope != passkeygrant.ScopeDevice || req.RpID != pkRp || req.Origin != pkOriginURL ||
		req.DeviceID != pkDeviceID || req.AuthTime != at.Unix() {
		t.Fatalf("request = %+v", req)
	}
}

// Without a fresh sign-in (an answer from Telegram, or a web session older
// than the window) the approval is not verified: no auth time is signed.
func TestPasskeyGrantStaleAnswerIsNotVerified(t *testing.T) {
	t.Parallel()
	e, g := passkeyEnv(t)
	ctx := context.Background()
	ch, cancel, _ := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0)
	defer cancel()
	next(t, ch)
	e.gw.Ask(sLive, passkeyGrantPrompt())
	_ = untilApproval(t, ch)
	// Telegram answers carry no sign-in time.
	if err := answerPasskey(hub.WithAnsweredVia(ctx, hub.AnsweredInTelegram), e, hub.ChoiceDevice); err != nil {
		t.Fatal(err)
	}
	// A web session older than the window verifies nothing.
	e.gw.Ask(sLive, passkeyGrantPrompt())
	_ = untilApproval(t, ch)
	old := time.Now().Add(-passkeygrant.AuthFreshWindow - time.Minute)
	if err := answerPasskey(hub.WithAnsweredAt(ctx, old.Unix()), e, hub.ChoiceOnce); err != nil {
		t.Fatal(err)
	}
	calls := g.calls()
	if len(calls) != 2 {
		t.Fatalf("calls = %+v", calls)
	}
	if calls[0].AuthTime != 0 || calls[0].Scope != passkeygrant.ScopeDevice {
		t.Fatalf("telegram request = %+v", calls[0])
	}
	if calls[1].AuthTime != 0 || calls[1].Scope != passkeygrant.ScopeOnce {
		t.Fatalf("stale web request = %+v", calls[1])
	}
}

// Deny signs nothing; a failed grant leaves the card open; the choices are
// the card's own.
func TestPasskeyGrantAnswerValidation(t *testing.T) {
	t.Parallel()
	e, g := passkeyEnv(t)
	ctx := context.Background()
	ch, cancel, _ := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0)
	defer cancel()
	next(t, ch)
	e.gw.Ask(sLive, passkeyGrantPrompt())
	_ = untilApproval(t, ch)
	if err := answerPasskey(ctx, e, hub.ChoiceDeny); err != nil {
		t.Fatal(err)
	}
	if calls := g.calls(); len(calls) != 0 {
		t.Fatalf("deny signed %+v", calls)
	}
	// A choice the card does not offer is refused.
	e.gw.Ask(sLive, passkeyGrantPrompt())
	_ = untilApproval(t, ch)
	if err := answerPasskey(ctx, e, "always"); err == nil {
		t.Fatal("an unknown choice was accepted")
	}
	// A grant that fails leaves the card waiting.
	e.gw.Ask(sLive, passkeyGrantPrompt())
	_ = untilApproval(t, ch)
	g.err = errors.New("offline")
	if err := answerPasskey(ctx, e, hub.ChoiceOnce); err == nil {
		t.Fatal("a failed grant was accepted")
	}
	if _, err := e.svc.PendingPrompt(ctx, userAlice, backendPC, sLive, passkeyPromptID); err != nil {
		t.Fatalf("the card did not stay open: %v", err)
	}
}

// "Approve without verification" signs no auth time, even when the web
// session is fresh: the person chose an unverified approval.
func TestPasskeyGrantUnverifiedChoiceSignsNoAuthTime(t *testing.T) {
	t.Parallel()
	e, g := passkeyEnv(t)
	ctx := context.Background()
	ch, cancel, _ := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0)
	defer cancel()
	next(t, ch)
	e.gw.Ask(sLive, passkeyGrantPrompt())
	_ = untilApproval(t, ch)
	fresh := hub.WithAnsweredAt(ctx, time.Now().Add(-time.Minute).Unix())
	if err := e.svc.AnswerPrompt(fresh, userAlice, backendPC, sLive, passkeyPromptID, hub.Answer{Choice: hub.ChoiceDevice, Unverified: true}); err != nil {
		t.Fatal(err)
	}
	if calls := g.calls(); len(calls) != 1 || calls[0].AuthTime != 0 {
		t.Fatalf("calls = %+v", calls)
	}
}
