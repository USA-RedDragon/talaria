package web_test

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"testing"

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
		Messages: []map[string]any{{kRole: roleUser, kText: "are they busy?", "display_metadata": gatewaytest.Authored("user", "")}}})
	// The stream as Hermes sent it: the line break before the third bullet
	// is not in any delta.
	parts := []string{"No. All three are doing real work right now.\n", "\n- **Hub tests:** green at 1:52 PM.\n", "- **Chat-list speed:** the lane ", "is rolling out.", "- **Dup fix:** this one.\n"}
	const secondReply = "Yes.\n\n- **One:** done.\n- **Two:** done too.\n"
	second := []string{"Yes.\n", "\n- **One:** done.\n- **Two:**", " done too.\n"}
	poke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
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
		case "/finish2":
			e.gw.FinishReply(id, secondReply)
		default:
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
