package service_test

import (
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
)

func TestAlertSubmission(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"alert_queue", "alert_notice"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			e := setup(t, fastSteer())
			running(t, e)
			wake := kind == "alert_notice"
			if err := e.svc.SubmitAlert(t.Context(), backendPC, sLive, "example", "alert body", wake); err != nil {
				t.Fatal(err)
			}
			if (len(e.gw.Steered()) > 0) != wake {
				t.Fatalf("unexpected steer: %v", e.gw.Steered())
			}
			for _, call := range e.gw.Calls() {
				if call.Method == gateway.MethodPromptSubmit {
					if call.Params["injected_kind"] != kind || call.Params["submission_id"] != "hermes-hub-alert-example" {
						t.Fatalf("submission: %+v", call.Params)
					}
					return
				}
			}
			t.Fatal("no submission")
		})
	}
}
