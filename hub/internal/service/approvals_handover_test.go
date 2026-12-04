package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

const sCarry = "s-carry"

// carried attaches to a session whose running turn waits on two approvals.
func carried(t *testing.T) (*env, <-chan hub.Event, func()) {
	t.Helper()
	e := setup(t, service.Options{})
	e.gw.AddSession(&gatewaytest.Session{ID: sCarry, Title: "Carry", Live: true, StartedAt: 1500, Running: true,
		Prompts: []gateway.Prompt{approvalPrompt("c-1"), approvalPrompt("c-2")}})
	ch, cancel, err := e.svc.Attach(context.Background(), userAlice, backendPC, sCarry, 0)
	if err != nil {
		t.Fatal(err)
	}
	next(t, ch)
	return e, ch, cancel
}

// lostWithin collects the ids the viewer is told are lost, until quiet.
func lostWithin(ch <-chan hub.Event, quiet time.Duration) (lost []string) {
	for {
		select {
		case ev := <-ch:
			if ev.Kind == hub.KindSnapshot {
				var sn struct {
					Prompts []struct {
						ID string `json:"prompt_id"`
					} `json:"prompts"`
				}
				_ = json.Unmarshal(ev.Data, &sn)
				if len(sn.Prompts) != 2 {
					lost = append(lost, "snapshot-with-"+strconv.Itoa(len(sn.Prompts))+"-prompts")
				}
			}
			if ev.Kind == hub.KindPromptLost {
				var p struct {
					IDs []string `json:"prompt_ids"`
				}
				_ = json.Unmarshal(ev.Data, &p)
				lost = append(lost, p.IDs...)
			}
		case <-time.After(quiet):
			return lost
		}
	}
}

func stillPending(t *testing.T, e *env, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if _, err := e.svc.PendingPrompt(context.Background(), userAlice, backendPC, sCarry, id); err != nil {
			t.Fatalf("%s: %v", id, err)
		}
	}
}

// A gateway that took over a carried turn may list no prompts yet and list
// them on the next snapshot: the cards are never told they are lost.
func TestSnapshotWithoutPromptsDuringHandoverNeverClosesThem(t *testing.T) {
	t.Parallel()
	e, ch, cancel := carried(t)
	defer cancel()
	e.gw.Withdraw(sCarry, "c-1", "c-2")
	e.gw.NewProcess(sCarry)
	e.gw.DropConnections()
	if lost := lostWithin(ch, 2*time.Second); len(lost) > 0 {
		t.Fatalf("closed on an empty snapshot: %v", lost)
	}
	stillPending(t, e, "c-1", "c-2")
	e.gw.AskSilently(sCarry, approvalPrompt("c-1"))
	e.gw.AskSilently(sCarry, approvalPrompt("c-2"))
	e.gw.NewProcess(sCarry)
	e.gw.DropConnections()
	if lost := lostWithin(ch, 2*time.Second); len(lost) > 0 {
		t.Fatalf("closed on a later snapshot: %v", lost)
	}
	stillPending(t, e, "c-1", "c-2")
}

// A restart with a new replay epoch that carried the running turn keeps
// the prompts the turn owns.
func TestRestartKeepsPromptsOfCarriedTurn(t *testing.T) {
	t.Parallel()
	e, ch, cancel := carried(t)
	defer cancel()
	e.gw.NewProcess(sCarry)
	e.gw.RestartConnections()
	if lost := lostWithin(ch, 2*time.Second); len(lost) > 0 {
		t.Fatalf("closed by a restart of a carried turn: %v", lost)
	}
	stillPending(t, e, "c-1", "c-2")
}

// A restart that did not carry the turn (it ended, a newer generation)
// closes what it dropped: that is the gateway's word the prompts are over.
func TestRestartWithoutCarryClosesDroppedPrompts(t *testing.T) {
	t.Parallel()
	e, ch, cancel := carried(t)
	defer cancel()
	e.gw.Withdraw(sCarry, "c-1", "c-2")
	e.gw.SetTurn(sCarry, false, 9)
	e.gw.NewProcess(sCarry)
	e.gw.DropConnections()
	deadline := time.After(5 * time.Second)
	var lost []string
	for len(lost) < 2 {
		select {
		case ev := <-ch:
			if ev.Kind == hub.KindPromptLost {
				var p struct {
					IDs []string `json:"prompt_ids"`
				}
				_ = json.Unmarshal(ev.Data, &p)
				lost = append(lost, p.IDs...)
			}
		case <-deadline:
			t.Fatalf("lost = %v", lost)
		}
	}
	if _, err := e.svc.PendingPrompt(context.Background(), userAlice, backendPC, sCarry, "c-1"); !errors.Is(err, hub.ErrUnknownApproval) {
		t.Fatalf("still pending: %v", err)
	}
}

// An answer to a prompt the hub does not hold yet (the gateway that took
// over lists it with no event) is not refused as unknown: the hub asks the
// gateway again and the gateway decides.
func TestAnswerReachesGatewayThatHoldsPromptTheHubLacks(t *testing.T) {
	t.Parallel()
	e, ch, cancel := carried(t)
	defer cancel()
	e.gw.AskSilently(sCarry, approvalPrompt("late-1"))
	err := e.svc.AnswerPrompt(context.Background(), userAlice, backendPC, sCarry, "late-1", hub.Answer{Choice: gateway.ChoiceOnce})
	if err != nil {
		t.Fatalf("answer = %v", err)
	}
	var sent bool
	for _, c := range e.gw.Calls() {
		sent = sent || (c.Method == gateway.MethodApproval && c.Params["prompt_id"] == "late-1" && c.Params["choice"] == gateway.ChoiceOnce)
	}
	if !sent {
		t.Fatal("the gateway got no answer")
	}
	_ = ch
}

// A prompt no gateway holds is still refused as unknown.
func TestAnswerToPromptNoGatewayHoldsIsUnknown(t *testing.T) {
	t.Parallel()
	e, _, cancel := carried(t)
	defer cancel()
	err := e.svc.AnswerPrompt(context.Background(), userAlice, backendPC, sCarry, "nobody-1", hub.Answer{Choice: gateway.ChoiceOnce})
	if !errors.Is(err, hub.ErrUnknownApproval) {
		t.Fatalf("answer = %v", err)
	}
}
