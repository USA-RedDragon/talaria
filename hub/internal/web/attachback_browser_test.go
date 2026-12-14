package web_test

import (
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A message with a picture sent to a running turn shows once, and in its
// place, when the reader leaves the chat and comes back, and after a reload.
// testdata/attachback/run.js drives the real page in headless Chrome.
func TestPictureMessageShowsOnceWhenReaderComesBack(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bin := chromePath(t)
	e := setup(t)
	e.gw.QueueWhileRunning = true
	e.gw.RealRows = true
	addBusyAndOther(e, 1764540001.0)
	// The page's driver asks for the turn to end; the gateway does it outside
	// the request, as Hermes does on its own.
	finish := make(chan string)
	go func() {
		for chat := range finish {
			e.gw.FinishTurn(chat)
		}
	}()
	t.Cleanup(func() { close(finish) })
	poke := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chat, ok := strings.CutPrefix(r.URL.Path, "/finish/")
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		finish <- chat
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(poke.Close)
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "attachback", "run.js"), bin, e.url, t.TempDir(), poke.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
