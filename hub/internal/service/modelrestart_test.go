package service_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

func liveRevision(t *testing.T, e *env) (string, int64) {
	t.Helper()
	s, ok := e.gw.Session(sLive)
	if !ok {
		t.Fatal("no live session")
	}
	return s.Model, s.Revision
}

// The answer to a confirmed pick is lost with the connection (a takeover
// closes it mid-call). The hub sends the same request again on the next
// connection, under the same request id, so Hermes applies the pick once
// and the page gets its answer instead of a 502.
func TestConfirmedPickWhoseAnswerIsLostAppliesOnce(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	e.gw.RequireConfirm(modelBig)
	ctx := context.Background()
	ask, err := e.svc.SetModel(ctx, userAlice, backendPC, sLive, provLocal, modelBig, "")
	if err != nil || ask.Status != hub.ModelConfirm {
		t.Fatalf("pick = %+v, %v", ask, err)
	}
	_, rev := liveRevision(t, e)
	e.gw.LoseNextAnswer(gateway.MethodMutate)
	change, err := e.svc.SetModel(ctx, userAlice, backendPC, sLive, provLocal, modelBig, ask.Confirm)
	if err != nil || change.Status != hub.ModelChanged {
		t.Fatalf("confirmed pick whose answer was lost = %+v, %v", change, err)
	}
	model, after := liveRevision(t, e)
	if model != modelBig || after != rev+1 {
		t.Fatalf("model %q at revision %d, want %q at %d: applied once", model, after, modelBig, rev+1)
	}
	ids := e.gw.MutateRequestIDs()
	if len(ids) != 3 || ids[1] != ids[2] || ids[0] == ids[1] {
		t.Fatalf("request ids %v: the resend must reuse the confirm's id", ids)
	}
}

// The request id the page gave for the user's action is the one Hermes
// sees, so a click sent again is the same action.
func TestPickUsesTheRequestIDOfTheUsersAction(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	ctx := hub.WithRequestID(context.Background(), "act-1")
	if _, err := e.svc.SetModel(ctx, userAlice, backendPC, sLive, provLocal, modelBig, ""); err != nil {
		t.Fatal(err)
	}
	if ids := e.gw.MutateRequestIDs(); !slices.Equal(ids, []string{"act-1"}) {
		t.Fatalf("request ids %v, want [act-1]", ids)
	}
}

// A pick made while Hermes restarts waits for the new Hermes and applies.
func TestPickDuringRestartWaitsForTheNewHermes(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	_, rev := liveRevision(t, e)
	e.gw.BeginRestart()
	e.gw.Stop()
	go func() {
		time.Sleep(700 * time.Millisecond)
		e.gw.FinishRestart()
	}()
	started := time.Now()
	change, err := e.svc.SetModel(context.Background(), userAlice, backendPC, sLive, provLocal, modelBig, "")
	if err != nil || change.Status != hub.ModelChanged {
		t.Fatalf("pick during a restart = %+v, %v", change, err)
	}
	if time.Since(started) < 500*time.Millisecond {
		t.Fatal("the pick did not wait for Hermes")
	}
	if model, after := liveRevision(t, e); model != modelBig || after != rev+1 {
		t.Fatalf("model %q at revision %d: applied once, at %d", model, after, rev+1)
	}
}

// A pick that cannot wait that long is answered plainly: not applied, Hermes
// is restarting, try again. It is the hub's own answer, never a 502.
func TestPickThatOutlastsTheRestartSaysItWasNotApplied(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	e.gw.BeginRestart()
	e.gw.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	_, err := e.svc.SetModel(ctx, userAlice, backendPC, sLive, provLocal, modelBig, "")
	if !errors.Is(err, hub.ErrBackendAway) {
		t.Fatalf("pick with Hermes away = %v, want ErrBackendAway", err)
	}
	for _, want := range []string{"not applied", "restarting", "try again"} {
		if !strings.Contains(strings.ToLower(err.Error()), want) {
			t.Fatalf("answer %q does not say %q", err, want)
		}
	}
}

// A confirmation for a pick that a newer one replaced is a plain refusal the
// page can act on.
func TestSupersededConfirmIsAConflictNotAGatewayFailure(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	e.gw.RefuseCalls(gateway.MethodMutate, gateway.ReasonPickSuperseded)
	_, err := e.svc.SetModel(context.Background(), userAlice, backendPC, sLive, provLocal, modelBig, "tok-big")
	if !errors.Is(err, hub.ErrPickSuperseded) {
		t.Fatalf("superseded confirm = %v, want ErrPickSuperseded", err)
	}
}

// The page sends the approved pick again after the first send committed and the hub saw the session move on
// (a reconnect after a takeover brings the new revision). Hermes keys a receipt on the fences too, so the
// send must carry the fences of its first: then Hermes answers with its receipt and the pick applies once,
// where fresh fences made it admission_conflict, a 502.
func TestApprovedPickSentAgainAfterItCommittedAppliesOnce(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	e.gw.RequireConfirm(modelBig)
	ask, err := e.svc.SetModel(context.Background(), userAlice, backendPC, sLive, provLocal, modelBig, "")
	if err != nil || ask.Status != hub.ModelConfirm {
		t.Fatalf("pick = %+v, %v", ask, err)
	}
	ctx := hub.WithRequestID(context.Background(), "act-approved")
	first, err := e.svc.SetModel(ctx, userAlice, backendPC, sLive, provLocal, modelBig, ask.Confirm)
	if err != nil || first.Status != hub.ModelChanged {
		t.Fatalf("approved pick = %+v, %v", first, err)
	}
	_, rev := liveRevision(t, e)
	again, err := e.svc.SetModel(ctx, userAlice, backendPC, sLive, provLocal, modelBig, ask.Confirm)
	if err != nil || again.Status != hub.ModelChanged {
		t.Fatalf("approved pick sent again = %+v, %v", again, err)
	}
	if model, after := liveRevision(t, e); model != modelBig || after != rev {
		t.Fatalf("model %q at revision %d, want %q at %d: applied once", model, after, modelBig, rev)
	}
}
