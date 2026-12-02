package service_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// The moment the running turn reads a steered input, Hermes lists it with
// read set; viewers hear it once, as input.read, with the IDs the page
// knows the input by. A Hermes that never sets it sends nothing.
func TestSteeredInputReadReachesViewers(t *testing.T) {
	t.Parallel()
	e := setup(t, fastSteer())
	running(t, e)
	ctx := context.Background()
	ch, stop, err := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	next(t, ch)
	const subID = "hermes-hub-agent-am_1"
	if out, err := e.svc.SubmitAgent(ctx, backendPC, sLive, subID, peerText, true); err != nil || out != hub.AgentSubmitSteered {
		t.Fatalf("submit = %q %v", out, err)
	}
	reads := func() []map[string]string {
		var got []map[string]string
		for {
			select {
			case ev := <-ch:
				if ev.Kind != hub.KindInputRead {
					continue
				}
				var d map[string]string
				if err := json.Unmarshal(ev.Data, &d); err != nil {
					t.Fatal(err)
				}
				got = append(got, d)
			case <-time.After(300 * time.Millisecond):
				return got
			}
		}
	}
	if got := reads(); len(got) != 0 {
		t.Fatalf("read before the turn took the input in: %v", got)
	}
	e.gw.MarkRead(sLive, subID)
	got := reads()
	if len(got) != 1 || got[0]["submission_id"] != subID || got[0]["admission_id"] == "" {
		t.Fatalf("read events = %v", got)
	}
	// The same pending list again says nothing more.
	e.gw.MarkRead(sLive, subID)
	if got := reads(); len(got) != 0 {
		t.Fatalf("read again: %v", got)
	}
}

// A snapshot lists a steering input the turn read with read set.
func TestSnapshotPendingCarriesRead(t *testing.T) {
	t.Parallel()
	e := setup(t, fastSteer())
	running(t, e)
	ctx := context.Background()
	first, stop, err := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	next(t, first)
	const subID = "hermes-hub-agent-am_1"
	if out, err := e.svc.SubmitAgent(ctx, backendPC, sLive, subID, peerText, true); err != nil || out != hub.AgentSubmitSteered {
		t.Fatalf("submit = %q %v", out, err)
	}
	e.gw.MarkRead(sLive, subID)
	ch, stop2, err := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop2()
	until(t, ch, hub.KindSnapshot) // the held one, then a fresh one
	evs := until(t, ch, hub.KindSnapshot)
	ev := evs[len(evs)-1]
	var snap hub.Snapshot
	if err := json.Unmarshal(ev.Data, &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Pending) != 1 || snap.Pending[0].Status != hub.PendingSteering || !snap.Pending[0].Read {
		t.Fatalf("pending = %+v (%s)", snap.Pending, ev.Data)
	}
}
