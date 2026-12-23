package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
)

// The last stream leaving cancels the shared activity producer. Its current
// read must not retain the session or start another read on the same socket.
func TestActivityReadStopsWithLastViewer(t *testing.T) {
	t.Parallel()
	for _, method := range []string{gateway.MethodSubagentList, gateway.MethodProcessList, gateway.MethodSessionTodos} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			e := activitySetup(t)
			seen, release := e.gw.StallNextObserved(method)
			defer release()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				if method == gateway.MethodSessionTodos {
					_, err := e.svc.Todos(ctx, userAlice, backendPC, sLive, "")
					done <- err
					return
				}
				_, err := e.svc.Activity(ctx, userAlice, backendPC, sLive)
				done <- err
			}()
			select {
			case <-seen:
			case <-time.After(2 * time.Second):
				t.Fatal("gateway never received the read")
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("canceled read: %v", err)
				}
			case <-time.After(500 * time.Millisecond):
				t.Fatal("activity still waiting for a reply after the last viewer left")
			}
			release()
			if result, err := e.svc.Prompt(t.Context(), userAlice, backendPC, sOther, "next"); err != nil || result.Held {
				t.Fatalf("submit after late reply: %+v, %v", result, err)
			}
			if e.gw.Opened() != 1 || e.gw.Submits() != 1 || calls(e, gateway.MethodDelegationStatus) != 0 ||
				(method == gateway.MethodSubagentList && calls(e, gateway.MethodProcessList) != 0) {
				t.Fatal("canceled activity reconnected, replayed the submit or continued reading")
			}
		})
	}
}
