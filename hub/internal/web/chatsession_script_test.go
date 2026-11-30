package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// chatsession.js settles the messages the user sent: a start Hermes's queue
// drain gives without the submission ID, and the check against the hub's
// queue on a stream that comes back and every 30 s.
func TestChatSessionPendingScript(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	files := withCards(t, []string{"times.js", "attach.js", "peer.js", "notice.js", "origin.js", fileToolCard, "toolgroup.js", "uistate.js", "stick.js",
		"pageblocks.js", "pagesend.js", "plain.js", "reconcile.js", "chatview.js", "chatsession.js"})
	args := make([]string, 0, 1+len(files))
	args = append(args, filepath.Join("testdata", "chatsession", "run.js"))
	for _, f := range files {
		args = append(args, filepath.Join("static", f))
	}
	out, err := exec.CommandContext(t.Context(), node, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
