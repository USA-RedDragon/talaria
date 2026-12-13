package web_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// GET .../inputs lists the inputs Hermes queues for the chat, by admission
// and submission ID; once the queue drained, it lists none. The page asks it
// to tell whether a message it shows as waiting still waits.
func TestInputsListsTheQueue(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.gw.AddSession(&gatewaytest.Session{ID: "q1", Title: "Queue", Live: true, StartedAt: 400})
	c := client(t)
	login(t, e, c)
	list := func() []map[string]string {
		resp, body := get(t, c, e.url+"/api/sessions/pc/q1/inputs")
		var got struct {
			Pending []map[string]string `json:"pending"`
		}
		if resp.StatusCode != http.StatusOK || json.Unmarshal([]byte(body), &got) != nil || got.Pending == nil {
			t.Fatalf("inputs = %d %s", resp.StatusCode, body)
		}
		return got.Pending
	}
	until := func(want int) []map[string]string {
		deadline := time.Now().Add(5 * time.Second)
		for {
			l := list()
			if len(l) == want || time.Now().After(deadline) {
				return l
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	if l := until(0); len(l) != 0 {
		t.Fatalf("a fresh chat lists %v", l)
	}
	e.gw.Publish("q1", gateway.InfoEvent, map[string]any{"pending": []gateway.PendingAdmission{
		{AdmissionID: "adm-q", Status: gateway.AdmissionQueued, Text: "we should ack that", InputID: "hub:aaaaaaaa-9"}}})
	l := until(1)
	if len(l) != 1 || l[0]["id"] != "adm-q" || l[0]["submission_id"] != "hub:aaaaaaaa-9" || l[0][keyStatus] != gateway.AdmissionQueued {
		t.Fatalf("inputs = %v", l)
	}
	e.gw.DrainQueued("q1", "hub:aaaaaaaa-9", "we should ack that")
	if l := until(0); len(l) != 0 {
		t.Fatalf("after the drain the hub still lists %v", l)
	}
}
