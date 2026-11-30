package web_test

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// Every approval the chat list counts shows in the open chat as a card with
// all of its choices, below everything the turn did since, and answering it
// there works. testdata/pendingcards/run.js drives the real page through the
// ways a card went missing: a chat opened again while its turn runs since the
// hub's snapshot (the card was drawn above the whole replayed turn), a turn
// that keeps working under a subagent's card, a chat opened again while
// Hermes refuses the resume (the page dropped the hub's copy that had the
// card), and an approval event the page never got (the page asks the hub
// for the prompts the list counts).
func TestPendingCardsInViewFirefox(t *testing.T) {
	t.Parallel()
	pendingCards(t, firefoxPath(t))
}

func TestPendingCardsInViewChrome(t *testing.T) {
	t.Parallel()
	pendingCards(t, chromePath(t))
}

func pendingCards(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	e.gw.AddSession(&gatewaytest.Session{ID: "c1", Title: "Permissions", Live: true, Running: true, StartedAt: 900,
		Messages: []map[string]any{{kRole: roleUser, kText: "Save the app's permissions."}}})
	e.gw.AddSession(&gatewaytest.Session{ID: "c2", Title: titleOther, Live: true, StartedAt: 700,
		Messages: []map[string]any{{kRole: roleUser, kText: textHello}, {kRole: roleAssistant, kText: "hi"}}})
	str := func(s string) *string { return &s }
	choices := []string{gateway.ChoiceOnce, gateway.ChoiceSession, gateway.ChoiceAlways, gateway.ChoiceDeny}
	// The page's driver asks the gateway for a step; it happens outside the
	// request, as Hermes does it on its own.
	type ask struct {
		op, id string
		done   chan struct{}
	}
	asks := make(chan ask)
	go func() {
		for a := range asks {
			switch a.op {
			case "rounds":
				for i := range 30 {
					e.gw.ToolRound("c1", a.id+"-"+strconv.Itoa(i), "terminal")
				}
			case "click":
				e.gw.Ask("c1", gateway.Prompt{Kind: gateway.PromptApproval, PromptID: a.id, Choices: choices,
					Command:     str("<browser_click> (plugin approval rule)"),
					Description: str("Prompt " + a.id + ": submit a form to github.com in the Firefox on device upstairs-pc."), Timeout: 1800})
			case "subagent":
				e.gw.Ask("c1", gateway.Prompt{Kind: gateway.PromptApproval, PromptID: a.id, Choices: choices,
					Command:     str(`<delegate_task> {"action": "steer", "subagent_id": "sa-4"}`),
					Description: str("Prompt " + a.id + ": a subagent asks."), Subagent: str("fork the agent"),
					Scope: str("this exact action"), Reason: str("Prompt " + a.id + ": the review model was unavailable."), Timeout: 1800})
			case pokeFinish:
				e.gw.FinishReply("c1", "Done with that.")
			case pokeStart:
				e.gw.StartElsewhere("c1", "sub-2", "Now save it.", false, true)
			case "refuse":
				e.gw.RefuseCalls(gateway.MethodSessionResume, gateway.ReasonSessionBusy)
			case "allow":
				e.gw.RefuseCalls(gateway.MethodSessionResume, "")
			}
			close(a.done)
		}
	}()
	t.Cleanup(func() { close(asks) })
	poke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		op, id, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
		a := ask{op: op, id: id, done: make(chan struct{})}
		asks <- a
		<-a.done
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(poke.Close)
	out, err := browserCmd(t.Context(), t, node, filepath.Join("testdata", "pendingcards", "run.js"), bin, e.url, t.TempDir(), poke.URL).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		for _, c := range e.gw.Calls() {
			if c.Method == gateway.MethodApproval && c.Params["prompt_id"] == "p5" && c.Params["choice"] == choiceSession {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the answer from the card that the page fetched never reached the gateway\n%s", out)
		}
		time.Sleep(50 * time.Millisecond)
	}
}
