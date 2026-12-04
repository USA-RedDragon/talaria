package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func runStreamScript(t *testing.T, script string, files ...string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	args := make([]string, 0, 1+len(files))
	args = append(args, filepath.Join("testdata", "stream", script))
	for _, f := range files {
		args = append(args, filepath.Join("static", f))
	}
	out, err := exec.CommandContext(t.Context(), node, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// The event stream owner waits longer after each stream that dies young,
// shows its banner after 5 seconds without a healthy stream and clears it
// when one is back, and checks the hub's version once, not per reconnect.
func TestEventStreamScript(t *testing.T) {
	t.Parallel()
	runStreamScript(t, "stream.js", "eventstream.js")
}

// A message the page sends again after a lost answer carries the same ID.
func TestSendScript(t *testing.T) {
	t.Parallel()
	runStreamScript(t, "send.js", "eventstream.js", "send.js")
}

// A snapshot that arrives after part of the page was drawn keeps the
// messages still being sent, maps the others by the ID they were sent
// under, and keeps the reader's place.
// A steer the running turn read shows in its stored row, not again at the
// end with the steers it holds.
func TestReconcileScript(t *testing.T) {
	t.Parallel()
	runStreamScript(t, "reconcile.js", "origin.js", "reconcile.js")
}

// Every pending approval gets a card with its own buttons; an answer reads
// as sent until Hermes settles it, a drop is not shown as an answer, and an
// answer Hermes does not confirm can be sent again.
func TestApprovalsScript(t *testing.T) {
	t.Parallel()
	runStreamScript(t, "approvals.js", "toolcard.js", filepath.Join("cards", "agents.js"), "questioncard.js", "approvals.js")
}

// The log stays at its end for a reader at the end through any change of
// its size, and on the same message for a reader above it; a scroll the
// layout caused is not the reader.
func TestStickScript(t *testing.T) {
	t.Parallel()
	runStreamScript(t, "stick.js", "stick.js")
}

// The chat list and the Activity panel keep the width the reader dragged
// them to, inside their limits and with the chat column kept at 384 px, per
// browser, with reset and the keys for it.
func TestSidebarsScript(t *testing.T) {
	t.Parallel()
	runStreamScript(t, "sidebars.js", "sidebars.js")
}

// What the reader opened or closed in the chat stays so when the page
// draws the nodes again.
func TestUIStateScript(t *testing.T) {
	t.Parallel()
	runStreamScript(t, "uistate.js", "uistate.js")
}

// A model pick that waited for the end of a turn can come back as a
// question or a refusal; the page reads both.
func TestModelPickScript(t *testing.T) {
	t.Parallel()
	runStreamScript(t, "modelpick.js", "modelpick.js")
}

// The page stream opens with the page's feeds, opens again for a new view,
// closes when the tab has been hidden a moment and opens when it is shown.
func TestPageStreamScript(t *testing.T) {
	t.Parallel()
	runStreamScript(t, "pagestream.js", "eventstream.js", "pagestream.js")
}

// A release named by the page stream reloads a quiet page and never a busy
// one, and a page on the stream asks /api/me for nothing on a timer.
func TestUpdateOnTheStreamScript(t *testing.T) {
	t.Parallel()
	runStreamScript(t, "update.js", "update.js")
}
