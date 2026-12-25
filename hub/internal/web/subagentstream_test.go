package web_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
)

const streamA = activityBase + "/subagents/" + subA + "/stream"

// A subagent's stream gives its steps as events with "<epoch>.<seq>" ids and
// its state; a step the chat's stream reports comes at once, not at the next
// read; a reconnect with the last id gets only what came after it.
func TestSubagentStream(t *testing.T) {
	t.Parallel()
	e := activityEnv(t)
	e.gw.SetCapabilities(gateway.CapTranscriptToolDetails)
	e.gw.AddChildRows("s1", subA, firstSteps()...)
	c := client(t)
	login(t, e, c)
	r, stop := stream(t, c, e.url+streamA, "")
	evs := readEvents(t, r, "subagent.state")
	got := make([]string, 0, len(evs))
	for _, ev := range evs {
		got = append(got, ev.kind+"#"+ev.id)
	}
	if strings.Join(got, ",") != "subagent.step#0.1,subagent.step#0.2,subagent.step#0.3,subagent.step#0.4,subagent.state#" {
		t.Fatalf("first events = %v", got)
	}
	var st struct{ Running, Live, Details bool }
	if json.Unmarshal(evs[len(evs)-1].data, &st) != nil || !st.Running || !st.Live || !st.Details {
		t.Fatalf("state = %s", evs[len(evs)-1].data)
	}
	e.gw.AddChildRows("s1", subA, map[string]any{kRole: roleAssistant, keyText: "Done.", kTimestamp: 1010.0})
	start := time.Now()
	e.gw.Publish("s1", "subagent.tool", map[string]any{"subagent_id": subA, "tool_name": "terminal"})
	next := readEvents(t, r, "subagent.step")
	if took := time.Since(start); took > 2*time.Second || next[len(next)-1].id != "0.5" {
		t.Fatalf("the new step came after %v as %+v", took, next)
	}
	stop()
	r2, stop2 := stream(t, c, e.url+streamA, "0.4")
	defer stop2()
	again := readEvents(t, r2, "subagent.state")
	if len(again) != 2 || again[0].id != "0.5" {
		t.Fatalf("resumed = %+v", again)
	}
}

// A step carries a long result cut, with its whole size as output_size; the
// subagent's tool-output gives the whole result. Another chat's subagent,
// or a call it does not have, is not found.
func TestSubagentToolOutput(t *testing.T) {
	t.Parallel()
	e := activityEnv(t)
	e.gw.SetCapabilities(gateway.CapTranscriptToolDetails)
	big := strings.Repeat("a line of the log\n", 2000)
	e.gw.AddChildRows("s1", subA,
		map[string]any{kRole: roleUser, keyText: goalRead, kTimestamp: 1000.0},
		map[string]any{kRole: roleAssistant, keyText: "", kTimestamp: 1001.0,
			kCalls: []map[string]any{{"id": "big1", fieldName: toolTerminal, kArgs: map[string]any{kCommand: "cat log"}}}},
		map[string]any{kRole: stepTool, fieldName: toolTerminal, kCallID: "big1", kTimestamp: 1002.0, sjResult: big, keyResultSize: len(big)},
	)
	c := client(t)
	login(t, e, c)
	r := steps(t, c, e.url+eventsA)
	var row struct {
		Content    string `json:"content"`
		OutputSize int    `json:"output_size"`
	}
	if len(r.Events) != 3 || json.Unmarshal(r.Events[2].Row, &row) != nil || row.OutputSize != len(big) || len(row.Content) >= len(big) {
		t.Fatalf("cut row: %d events, output_size %d, %d of %d", len(r.Events), row.OutputSize, len(row.Content), len(big))
	}
	resp, body := get(t, c, e.url+activityBase+"/subagents/"+subA+"/tool-output?call=big1")
	var full struct {
		Content string `json:"content"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal([]byte(body), &full) != nil || full.Content != big {
		t.Fatalf("tool-output = %d, %d of %d", resp.StatusCode, len(full.Content), len(big))
	}
	if resp, _ := get(t, c, e.url+activityBase+"/subagents/"+subA+"/tool-output?call=nope"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("an unknown call = %d", resp.StatusCode)
	}
	if resp, _ := get(t, c, e.url+activityBase+"/subagents/"+subA+"/tool-output"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("no call = %d", resp.StatusCode)
	}
}

func childReads(e *hubEnv) int {
	n := 0
	for _, c := range e.gw.Calls() {
		if c.Method == "session.transcript" && c.Params[keySubagentID] == subA {
			n++
		}
	}
	return n
}

func publishBurst(e *hubEnv, n int) {
	for range n {
		time.Sleep(15 * time.Millisecond)
		e.gw.Publish("s1", "subagent.tool", map[string]any{keySubagentID: subA, "tool_name": toolTerminal})
	}
}

// A burst of the chat's subagent events makes the pane read at most once
// after the gap, and the last event's state still arrives.
func TestSubagentStreamCoalescesEventReads(t *testing.T) {
	t.Parallel()
	e := activityEnv(t)
	e.gw.SetCapabilities(gateway.CapTranscriptToolDetails)
	e.gw.AddChildRows("s1", subA, firstSteps()...)
	c := client(t)
	login(t, e, c)
	r, stop := stream(t, c, e.url+streamA, "")
	defer stop()
	readEvents(t, r, "subagent.state")
	time.Sleep(250 * time.Millisecond)
	before := childReads(e)
	e.gw.AddChildRows("s1", subA, map[string]any{kRole: roleAssistant, keyText: "Finished.", kTimestamp: 1010.0})
	publishBurst(e, 50)
	next := readEvents(t, r, "subagent.step")
	if next[len(next)-1].id != finalSeq {
		t.Fatalf("the last step did not arrive: %+v", next)
	}
	time.Sleep(500 * time.Millisecond)
	if got := childReads(e) - before; got > 2 {
		t.Fatalf("50 events made %d reads", got)
	}
}

// A pane that closed reads nothing more, not even the trailing read of a
// burst.
func TestSubagentStreamNoReadAfterClose(t *testing.T) {
	t.Parallel()
	e := activityEnv(t)
	e.gw.SetCapabilities(gateway.CapTranscriptToolDetails)
	e.gw.AddChildRows("s1", subA, firstSteps()...)
	c := client(t)
	login(t, e, c)
	r, stop := stream(t, c, e.url+streamA, "")
	readEvents(t, r, "subagent.state")
	publishBurst(e, 50)
	stop()
	time.Sleep(200 * time.Millisecond)
	closed := childReads(e)
	time.Sleep(3500 * time.Millisecond)
	if got := childReads(e); got != closed {
		t.Fatalf("%d reads after the pane closed", got-closed)
	}
}
