package web_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// While Hermes takes seconds to answer session.resume (a very long chat) and the
// hub's own call timeout passes, with more viewers on the same chat, a picture sent
// to a running turn shows once, no compaction notice or empty goal card is drawn, and
// the hub never sends the same input to Hermes twice. testdata/slowresume/run.js
// switches chats and back and reloads, in Chrome and in Firefox.
func TestSlowResumeStormDrawsNothingTwiceChrome(t *testing.T) {
	t.Parallel()
	slowResumeStorm(t, chromePath(t))
}

func TestSlowResumeStormDrawsNothingTwiceFirefox(t *testing.T) {
	t.Parallel()
	slowResumeStorm(t, firefoxPath(t))
}

const chatReturning = "returning"

func slowResumeStorm(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setupService(t, nil, func(o *service.Options) {
		o.StallAfter = 300 * time.Millisecond
		o.CallTimeout = 600 * time.Millisecond
		o.LongCallTimeout = 10 * time.Second
	})
	e.gw.QueueWhileRunning = true
	turns := func(id string) []map[string]any {
		ms := make([]map[string]any, 0, 12)
		for i := range 6 {
			ms = append(ms, map[string]any{kRole: roleUser, kText: fmt.Sprintf("%s question %d", id, i)},
				map[string]any{kRole: roleAssistant, kText: strings.Repeat(fmt.Sprintf("%s answer %d. ", id, i), 6)})
		}
		return ms
	}
	e.gw.AddSession(&gatewaytest.Session{ID: chatWork, Title: "Storm", Live: true, StartedAt: 900, Messages: turns(chatWork)})
	e.gw.AddSession(&gatewaytest.Session{ID: chatElsewhere, Title: titleOther, Live: true, StartedAt: 700, Messages: turns(chatElsewhere)})
	e.gw.AddSession(&gatewaytest.Session{ID: chatReturning, Title: "Returning", Live: true, StartedAt: 600, Messages: turns(chatReturning)})
	var slow atomic.Bool
	e.gw.SlowResume(func(id string) time.Duration {
		if (id == chatWork || id == chatReturning) && slow.Load() {
			return 2500 * time.Millisecond
		}
		return 0
	})
	// Two more viewers on the chat, as other tabs and devices.
	for range 2 {
		go func() {
			ch, stop, err := e.svc.Attach(context.Background(), userAlice, "pc", chatWork, 0)
			if err != nil {
				return
			}
			defer stop()
			for {
				select {
				case <-t.Context().Done():
					return
				case _, ok := <-ch:
					if !ok {
						return
					}
				}
			}
		}()
	}
	// The page's driver asks for a turn to start or end; the gateway does it
	// outside the request, as Hermes does on its own.
	type ask struct {
		verb, chat string
		done       chan struct{}
	}
	asks := make(chan ask)
	go func() {
		for a := range asks {
			switch {
			case a.verb == pokeStart:
				e.gw.StartElsewhere(a.chat, "tui-"+a.chat, "long job in "+a.chat, false, true)
			case a.chat == chatReturning:
				e.gw.FinishReply(a.chat, "reply while away")
			default:
				e.gw.FinishTurn(a.chat)
			}
			close(a.done)
		}
	}()
	t.Cleanup(func() { close(asks) })
	poke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
		switch {
		case len(parts) == 2 && (parts[0] == pokeStart || parts[0] == pokeFinish):
			a := ask{verb: parts[0], chat: parts[1], done: make(chan struct{})}
			asks <- a
			<-a.done
		case len(parts) == 2 && parts[0] == "slow":
			slow.Store(true)
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(poke.Close)
	out, err := browserCmd(t.Context(), t, node, filepath.Join("testdata", "slowresume", "run.js"), bin, e.url, t.TempDir(), poke.URL).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if os.Getenv("SLOWRESUME_DEBUG") != "" {
		t.Logf("%s", out)
	}
	// Nothing already sent is sent again: each submission is one call, each carries its id,
	// and no text goes to Hermes under two ids.
	checkStormCalls(t, e)
}

func checkStormCalls(t *testing.T, e *hubEnv) {
	t.Helper()
	resumes := 0
	for _, call := range e.gw.Calls() {
		if call.Method == gateway.MethodSessionResume && call.Params["session_id"] == chatReturning {
			resumes++
		}
	}
	if resumes != 1 {
		t.Errorf("returning to a buffered reply took %d resumes, want only the original open", resumes)
	}
	byText := map[string]map[string]bool{}
	ids := map[string]int{}
	for _, c := range e.gw.Calls() {
		if c.Method != gateway.MethodPromptSubmit {
			continue
		}
		id, _ := c.Params["submission_id"].(string)
		txt, _ := c.Params["text"].(string)
		if id == "" {
			t.Errorf("prompt.submit without a submission_id: %v", c.Params)
		}
		ids[id]++
		if byText[txt] == nil {
			byText[txt] = map[string]bool{}
		}
		byText[txt][id] = true
	}
	for id, n := range ids {
		if n > 1 {
			t.Errorf("submission %s sent %d times", id, n)
		}
	}
	for txt, set := range byText {
		if len(set) > 1 {
			t.Errorf("text %q sent under %d submission ids", txt, len(set))
		}
	}
}
