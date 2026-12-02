package web_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// What waits for the end of a running turn says so, and the page handles
// the hub's input.read event (testdata/chatsession/run.js drives it).
func TestPageWordsForHeldInputs(t *testing.T) {
	t.Parallel()
	app, err := os.ReadFile(filepath.Join("static", "app.js"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`later: "Queued for the end of the turn"`, `atend: "Arrives when this turn ends"`, `waiting: "Waiting to run"`, `steered: "Sent to the running turn"`} {
		if !strings.Contains(string(app), want) {
			t.Errorf("app.js lacks %s", want)
		}
	}
	chat, err := os.ReadFile(filepath.Join("static", "chatsession.js"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(chat), `case "input.read"`) {
		t.Error("chatsession.js does not handle input.read")
	}
}
