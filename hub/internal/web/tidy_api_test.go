package web_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/device/devicetest"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

type tidyBody struct {
	Chat string `json:"chat"`
}

type tidyAnswer struct {
	State     string `json:"state"`
	SessionID string `json:"session_id"`
}

// POST /api/leftovers/{backend}/tidy submits the plugin's review to the chat
// as an injected message; a chat that runs a turn queues it with no error.
func TestLeftoversTidyAPI(t *testing.T) {
	t.Parallel()
	e, plugin := setupLeftovers(t)
	e.gw.HoldTurns = true
	e.gw.AddSession(&gatewaytest.Session{ID: tidyChatIdle, Title: "idle", Live: true, StartedAt: 900})
	e.gw.AddSession(&gatewaytest.Session{ID: tidyChatRunning, Title: "running", Live: true, Running: true, StartedAt: 800})
	e.gw.AddSession(&gatewaytest.Session{ID: tidyChatError, Title: "offline", Live: true, StartedAt: 700})
	plugin.SetLeftovers(tidyFixture(time.Now()))
	plugin.LeftoverOffline(tidyChatError)
	c := client(t)
	m := login(t, e, c)
	url := e.url + "/api/leftovers/pc/tidy"
	if code := apiJSON(t, c, http.MethodPost, url, "", tidyBody{tidyChatIdle}, nil); code != http.StatusForbidden {
		t.Fatalf("tidy without CSRF = %d", code)
	}
	if code := apiJSON(t, c, http.MethodPost, url, m.CSRF, tidyBody{}, nil); code != http.StatusBadRequest {
		t.Fatalf("tidy without a chat = %d", code)
	}
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/leftovers/home/tidy", m.CSRF, tidyBody{tidyChatIdle}, nil); code != http.StatusForbidden {
		t.Fatalf("a backend alice may not use = %d", code)
	}
	var out tidyAnswer
	if code := apiJSON(t, c, http.MethodPost, url, m.CSRF, tidyBody{"no-such-chat"}, &out); code != http.StatusNotFound {
		t.Fatalf("a chat with no leftovers = %d %+v", code, out)
	}
	var refused map[string]any
	if code := apiJSON(t, c, http.MethodPost, url, m.CSRF, tidyBody{tidyChatError}, &refused); code != http.StatusConflict || errText(refused) != "The computer is offline" {
		t.Fatalf("offline = %d %v", code, refused)
	}

	out = tidyAnswer{}
	if code := apiJSON(t, c, http.MethodPost, url, m.CSRF, tidyBody{tidyChatIdle}, &out); code != http.StatusOK || out.State != hub.ReviewRunning || out.SessionID != tidyChatIdle {
		t.Fatalf("idle chat = %d %+v", code, out)
	}
	var subs []map[string]any
	for _, call := range e.gw.Calls() {
		if call.Method == gateway.MethodPromptSubmit {
			subs = append(subs, call.Params)
		}
	}
	if len(subs) != 1 || subs[0]["injected_kind"] != "leftovers_review" || subs[0]["text"] != devicetest.TidyText || subs[0]["session_id"] != tidyChatIdle {
		t.Fatalf("submits = %+v", subs)
	}
	var st hub.ReviewState
	if code := apiJSON(t, c, http.MethodGet, url+"?session="+tidyChatIdle, "", nil, &st); code != http.StatusOK || st.State != hub.ReviewRunning {
		t.Fatalf("state = %d %+v", code, st)
	}
	if code := apiJSON(t, c, http.MethodGet, url, "", nil, nil); code != http.StatusBadRequest {
		t.Fatalf("state without a session = %d", code)
	}

	// A chat that runs a turn queues the review: no error, nothing sent yet.
	out = tidyAnswer{}
	if code := apiJSON(t, c, http.MethodPost, url, m.CSRF, tidyBody{tidyChatRunning}, &out); code != http.StatusOK || out.State != hub.ReviewQueued {
		t.Fatalf("running chat = %d %+v", code, out)
	}
	if code := apiJSON(t, c, http.MethodGet, url+"?session="+tidyChatRunning, "", nil, &st); code != http.StatusOK || st.State != hub.ReviewQueued {
		t.Fatalf("queued state = %d %+v", code, st)
	}
	if n := e.gw.Submits(); n != 1 {
		t.Fatalf("%d prompts submitted, want only the idle chat's", n)
	}
}
