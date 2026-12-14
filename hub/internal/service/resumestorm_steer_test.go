package service_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// A steer whose prompt.submit Hermes did not answer in time is sent again by the
// page under the same ID. However many tries there are, Hermes gets one input: every
// prompt.submit carries the ID, the pending list has one entry with that ID, and no
// other copy of the text (a steered one with no submission_id) is stored or listed.
func TestSteerResentAfterTimeoutIsOneInputWithItsID(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{StallAfter: 100 * time.Millisecond, CallTimeout: 150 * time.Millisecond,
		LongCallTimeout: 300 * time.Millisecond, HoldRetryMin: 20 * time.Millisecond, HoldRetryMax: 100 * time.Millisecond,
		SteerWindow: 500 * time.Millisecond, SteerRetry: 20 * time.Millisecond})
	ctx := context.Background()
	ch, stop, err := e.svc.Attach(ctx, userAlice, backendPC, sLive, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	next(t, ch)
	running(t, e)
	release := e.gw.StallNext(gateway.MethodPromptSubmit)
	t.Cleanup(release)
	sctx := hub.WithSteer(hub.WithSubmissionID(ctx, "img-1"))
	for range 3 {
		res, err := e.svc.Prompt(sctx, userAlice, backendPC, sLive, textSteer)
		t.Logf("try: %+v %v", res, err)
	}
	release()
	time.Sleep(1500 * time.Millisecond)
	res, err := e.svc.Prompt(sctx, userAlice, backendPC, sLive, textSteer)
	t.Logf("after release: %+v %v", res, err)
	time.Sleep(500 * time.Millisecond)
	ids := map[string]int{}
	for _, c := range e.gw.Calls() {
		if c.Method != gateway.MethodPromptSubmit {
			continue
		}
		id, _ := c.Params["submission_id"].(string)
		if id == "" {
			t.Errorf("prompt.submit without submission_id: %v", c.Params)
		}
		ids[id]++
	}
	t.Logf("submit ids %v", ids)
	if len(ids) != 1 || ids["img-1"] == 0 {
		t.Errorf("submit ids = %v, want only img-1", ids)
	}
	s, _ := e.gw.Session(sLive)
	copies := 0
	for _, m := range s.Messages {
		if tx, _ := m["text"].(string); strings.Contains(tx, textSteer) {
			copies++
			t.Logf("stored row: %v", m)
		}
	}
	for _, p := range s.Pending {
		t.Logf("pending: %+v", p)
		if p.InputID == "" {
			t.Errorf("pending input without a submission id: %+v", p)
		}
	}
	if len(s.Pending)+copies > 1 {
		t.Errorf("%d pending + %d stored copies of one steer, want 1", len(s.Pending), copies)
	}
	in, _ := e.svc.PendingInputs(ctx, userAlice, backendPC, sLive)
	t.Logf("hub inputs %+v", in)
	for _, i := range in {
		if i.SubmissionID == "" {
			t.Errorf("hub lists an input with no submission id: %+v", i)
		}
	}
}
