package web_test

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// streamDupeReply is the reply as Hermes stores it, with its list.
const streamDupeReply = "No. All three are doing real work right now.\n\n- **Hub tests:** green at 1:52 PM.\n- **Chat-list speed:** the lane is rolling out.\n- **Dup fix:** this one.\n"

// A reply streams to the page, the page's event stream drops mid-reply and
// comes back, and the reply ends: the page shows one bubble with the text
// Hermes stored, the list intact even where the stream lost a line break.
// A page opened in the moment between Hermes storing the reply and ending
// the turn gets the stored row in its snapshot and the stream after it,
// and shows the reply once too. testdata/streamdupe/run.js drives the real
// page through a proxy that cuts its event stream, in Chrome and Firefox.
func TestStreamedReplyShowsOnceChrome(t *testing.T) {
	t.Parallel()
	streamedReplyOnce(t, chromePath(t))
}

func TestStreamedReplyShowsOnceFirefox(t *testing.T) {
	t.Parallel()
	streamedReplyOnce(t, firefoxPath(t))
}

func streamedReplyOnce(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	const id = "s-dupe"
	e.gw.AddSession(&gatewaytest.Session{ID: id, Title: "Dupe", Live: true, Running: true, StartedAt: 900,
		Messages: []map[string]any{{kRole: roleUser, kText: "are they busy?", keyDisplayMeta: gatewaytest.Authored("user", "")}}})
	// The stream as Hermes sent it: the line break before the third bullet
	// is not in any delta.
	parts := []string{"No. All three are doing real work right now.\n", "\n- **Hub tests:** green at 1:52 PM.\n", "- **Chat-list speed:** the lane ", "is rolling out.", "- **Dup fix:** this one.\n"}
	const secondReply = "Yes.\n\n- **One:** done.\n- **Two:** done too.\n"
	second := []string{"Yes.\n", "\n- **One:** done.\n- **Two:**", " done too.\n"}
	resuming := make(chan struct{})
	var once sync.Once
	step := func(name string) bool {
		switch name {
		case "/start":
			e.gw.Publish(id, "message.start", map[string]any{})
			for _, d := range parts[:2] {
				e.gw.Publish(id, "message.delta", map[string]any{kText: d})
			}
		case "/more":
			for _, d := range parts[2:] {
				e.gw.Publish(id, "message.delta", map[string]any{kText: d})
			}
		case "/finish":
			e.gw.FinishReply(id, streamDupeReply)
		case "/again":
			e.gw.StoreUser(id, "and the other one?")
			e.gw.Publish(id, "message.start", map[string]any{})
			for _, d := range second[:2] {
				e.gw.Publish(id, "message.delta", map[string]any{kText: d})
			}
			e.gw.Publish(id, "message.delta", map[string]any{kText: second[2]})
			e.gw.StoreReply(id, secondReply)
		case "/warm":
			e.gw.StoreUser(id, "one more")
			e.gw.SetRunning(id, true)
			e.gw.Publish(id, "message.start", map[string]any{})
			e.gw.SlowResume(func(string) time.Duration {
				once.Do(func() { close(resuming) })
				return 2 * time.Second
			})
		case "/during":
			select {
			case <-resuming:
			case <-time.After(5 * time.Second):
				return false
			}
			for range 12 {
				e.gw.Publish(id, "message.delta", map[string]any{kText: "stream "})
				time.Sleep(75 * time.Millisecond)
			}
		case "/after":
			e.gw.Publish(id, "message.delta", map[string]any{kText: "end"})
		case "/finish2":
			e.gw.FinishReply(id, secondReply)
		default:
			return false
		}
		return true
	}
	type ask struct {
		name string
		done chan bool
	}
	steps := make(chan ask)
	go func() {
		for a := range steps {
			a.done <- step(a.name)
		}
	}()
	t.Cleanup(func() { close(steps) })
	poke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		done := make(chan bool)
		steps <- ask{r.URL.Path, done}
		if !<-done {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(poke.Close)
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "streamdupe", "run.js"), bin, e.url, t.TempDir(), poke.URL, id)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	} else {
		t.Logf("%s", out)
	}
}
