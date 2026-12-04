package web_test

import (
	"bufio"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// keySubagentID names the subagent of a subagent event.
const keySubagentID = "subagent_id"

// actPush is an activity.state push.
type actPush struct {
	Activity struct {
		Subagents []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"subagents"`
		Processes []struct {
			ID string `json:"id"`
		} `json:"processes"`
	} `json:"activity"`
	Todos struct {
		Supported bool `json:"supported"`
	} `json:"todos"`
}

func nextActPush(t *testing.T, r *bufio.Reader, within time.Duration) actPush {
	t.Helper()
	got := make(chan actPush, 1)
	go func() {
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				close(got)
				return
			}
			d, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), "data: ")
			if !ok {
				continue
			}
			var f struct {
				Kind string  `json:"kind"`
				Data actPush `json:"data"`
			}
			if json.Unmarshal([]byte(d), &f) == nil && f.Kind == "activity.state" {
				got <- f.Data
				return
			}
		}
	}()
	select {
	case p, ok := <-got:
		if !ok {
			t.Fatal("stream ended before an activity push")
		}
		return p
	case <-time.After(within):
		t.Fatalf("no activity push within %s", within)
	}
	return actPush{}
}

func gwCalls(e *hubEnv, method string) int {
	n := 0
	for _, c := range e.gw.Calls() {
		if c.Method == method {
			n++
		}
	}
	return n
}

// A chat's stream brings its activity at once, again when a subagent ends, and reads
// nothing from Hermes while nothing happens.
func TestTheChatsActivityIsPushed(t *testing.T) {
	t.Parallel()
	e := pushHub(t)
	running := statusRunning
	e.gw.AddSession(&gatewaytest.Session{ID: "work", Title: "Work", Live: true, StartedAt: 400,
		Subagents: []gateway.SubagentRow{{SubagentID: "sa-1", Goal: "look", Status: &running}}})
	c := client(t)
	login(t, e, c)
	r, stop := stream(t, c, e.url+"/api/sessions/pc/work/events", "")
	defer stop()
	first := nextActPush(t, r, 3*time.Second)
	if len(first.Activity.Subagents) != 1 || first.Activity.Subagents[0].Status != statusRunning {
		t.Fatalf("first push %+v", first)
	}
	before := gwCalls(e, gateway.MethodSubagentList)
	time.Sleep(1500 * time.Millisecond)
	if n := gwCalls(e, gateway.MethodSubagentList) - before; n != 0 {
		t.Fatalf("%d subagent.list calls while nothing happened", n)
	}
	e.gw.SetSubagentStatus("work", "sa-1", "completed")
	e.gw.Publish("work", "subagent.complete", map[string]any{keySubagentID: "sa-1", keyStatus: "completed"})
	deadline := time.Now().Add(3 * time.Second)
	for {
		p := nextActPush(t, r, time.Until(deadline))
		if len(p.Activity.Subagents) == 1 && p.Activity.Subagents[0].Status == "completed" {
			break
		}
	}
	if n := gwCalls(e, gateway.MethodDelegationStatus); n > 1 {
		t.Fatalf("delegation.status read %d times", n)
	}
}
