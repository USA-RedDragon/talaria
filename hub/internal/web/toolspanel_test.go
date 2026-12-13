package web_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/agentcfg/agentcfgtest"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
)

// The quick panel's summary is read from the agent once and then served from
// the hub's cache: a slow agent never holds the panel, and a change made
// through the hub shows at once.

const panelFast = 200 * time.Millisecond

func TestAgentSummaryServedFromCacheWhileAgentIsSlow(t *testing.T) {
	t.Parallel()
	e := setupAgent(t)
	c := client(t)
	m := login(t, e.hubEnv, c)
	url := e.url + "/api/agent/pc/summary"
	if code, _, text := call(t, c, http.MethodGet, url, "", nil); code != http.StatusOK {
		t.Fatalf("first summary = %d %s", code, text)
	}
	e.pc.Edit(func(a *agentcfgtest.Agent) { a.Delay = 3 * time.Second })
	t0 := time.Now()
	code, out, text := call(t, c, http.MethodGet, url, "", nil)
	if d := time.Since(t0); code != http.StatusOK || d > panelFast {
		t.Fatalf("summary with a slow agent = %d in %v, want 200 within %v: %s", code, d, panelFast, text)
	}
	if out["admin"] != true {
		t.Fatalf("summary = %s", text)
	}
	// A change through the hub is not hidden by the kept answer.
	e.pc.Edit(func(a *agentcfgtest.Agent) { a.Delay = 0 })
	if code, _, text := call(t, c, http.MethodPut, e.url+"/api/agent/pc/tools/image_gen", m.CSRF, map[string]any{keyEnabled: true}); code != http.StatusOK {
		t.Fatalf("toggle = %d %s", code, text)
	}
	_, _, text = call(t, c, http.MethodGet, url, "", nil)
	if !strings.Contains(text, `"name":"image_gen"`) || !strings.Contains(text, `"enabled":true`) {
		t.Fatalf("summary after a change = %s", text)
	}
	var on int
	for _, p := range e.pc.Paths {
		if p == "GET /api/tools/toolsets" {
			on++
		}
	}
	if on < 2 {
		t.Fatalf("the change did not drop the kept summary: %v", e.pc.Paths)
	}
}

func TestAgentSummaryReadsTheAgentOnce(t *testing.T) {
	t.Parallel()
	e := setupAgent(t)
	c := client(t)
	login(t, e.hubEnv, c)
	for range 5 {
		if code, _, text := call(t, c, http.MethodGet, e.url+"/api/agent/pc/summary", "", nil); code != http.StatusOK {
			t.Fatalf("summary = %d %s", code, text)
		}
	}
	n := 0
	for _, p := range e.pc.Paths {
		if p == "GET /api/config" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("agent config reads = %d, want 1: %v", n, e.pc.Paths)
	}
}

func TestYoloServedFromCacheWhileChatIsBusy(t *testing.T) {
	t.Parallel()
	e := setupAgent(t)
	c := client(t)
	m := login(t, e.hubEnv, c)
	url := e.url + "/api/sessions/pc/s1/yolo"
	if code, out, text := call(t, c, http.MethodGet, url, "", nil); code != http.StatusOK || out[keyEnabled] != false {
		t.Fatalf("first yolo = %d %s", code, text)
	}
	release := e.gw.StallNext(gateway.MethodConfigGet)
	defer release()
	t0 := time.Now()
	if code, out, text := call(t, c, http.MethodGet, url, "", nil); code != http.StatusOK || out[keyEnabled] != false || time.Since(t0) > panelFast {
		t.Fatalf("yolo of a busy chat = %d %s in %v, want the kept answer within %v", code, text, time.Since(t0), panelFast)
	}
	release()
	if code, _, text := call(t, c, http.MethodPut, url, m.CSRF, map[string]any{keyEnabled: true}); code != http.StatusOK {
		t.Fatalf("turn on = %d %s", code, text)
	}
	if code, out, text := call(t, c, http.MethodGet, url, "", nil); code != http.StatusOK || out[keyEnabled] != true {
		t.Fatalf("yolo after turning it on = %d %s", code, text)
	}
}
