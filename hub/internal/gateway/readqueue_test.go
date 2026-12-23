package gateway_test

import (
	"encoding/json"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

func TestReadQueueDoesNotReplayMutations(t *testing.T) {
	t.Parallel()
	g := gatewaytest.New(gwUser, "pw")
	defer g.Close()
	d := gateway.NewDialer(gateway.Credentials{BaseURL: g.URL(), Provider: providerBasic, Username: gwUser, Password: "pw"})
	c, err := d.Dial(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, method := range []string{gateway.MethodPromptSubmit, gateway.MethodInterrupt, gateway.MethodMutate, gateway.MethodSessionResume, "unknown.method"} {
		g.FillReadQueue(method, 1)
		before := len(g.Calls())
		err := c.Call(t.Context(), method, gateway.SessionParams{SessionID: "a"}, nil)
		if !gateway.ReadQueueFull(err) || gateway.Retryable(err) || len(g.Calls()) != before+1 {
			t.Errorf("%s: %v, %d attempts", method, err, len(g.Calls())-before)
		}
	}
}

func TestReadQueueRetriesWithFreshIDs(t *testing.T) {
	t.Parallel()
	g := gatewaytest.New(gwUser, "pw")
	defer g.Close()
	d := gateway.NewDialer(gateway.Credentials{BaseURL: g.URL(), Provider: providerBasic, Username: gwUser, Password: "pw"})
	c, err := d.Dial(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, method := range []string{gateway.MethodSessionList, gateway.MethodTranscript, "session.active_list", "session.context_breakdown", "session.account_usage"} {
		g.FillReadQueue(method, 1)
		// End on a second, non-retryable refusal, independent of which
		// of these read handlers the test gateway implements.
		g.RefuseCalls(method, "permission_denied")
		before := len(g.Calls())
		params := json.RawMessage(`{"session_id":"archive","cursor":"anchor"}`)
		err := c.Call(t.Context(), method, params, nil)
		calls := g.Calls()[before:]
		if err == nil || gateway.ReadQueueFull(err) || len(calls) != 2 {
			t.Fatalf("%s: %v, %d attempts", method, err, len(calls))
		}
		var previous int64
		for _, call := range calls {
			var frame struct {
				ID     int64
				Params json.RawMessage
			}
			if json.Unmarshal(call.Raw, &frame) != nil || frame.ID <= previous || call.Method != method || string(frame.Params) != string(params) {
				t.Fatalf("%s after ID %d: %s", method, previous, call.Raw)
			}
			previous = frame.ID
		}
	}
}

func TestReadQueueRequiresStructuredRefusal(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		`{"code":4001,"message":"read_queue_full","data":{"reason":"read_queue_full","retryable":true}}`,
		`{"code":-32000,"message":"read_queue_full"}`,
		`{"code":-32000,"message":"read_queue_full","data":{"reason":"read_queue_full","retryable":false}}`,
		`{"code":-32000,"message":"read_queue_full","data":{"reason":"other","retryable":true}}`,
		`{"code":-32000,"message":"other","data":{"reason":"read_queue_full","retryable":true}}`,
	} {
		var rpc gateway.RPCError
		if err := json.Unmarshal([]byte(raw), &rpc); err != nil {
			t.Fatal(err)
		}
		if gateway.ReadQueueFull(&rpc) {
			t.Errorf("misclassified %s", raw)
		}
	}
}
