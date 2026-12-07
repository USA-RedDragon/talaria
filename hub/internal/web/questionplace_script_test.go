package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// A subagent's question answered hours ago comes back with every snapshot of
// a chat whose subagent still runs. Its settled card sits among the messages
// at the time it was answered, never pinned below the newest ones.
func TestAnsweredSubagentQuestionKeepsItsPlaceScript(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	files := withCards(t, []string{"times.js", "attach.js", "peer.js", "notice.js", "origin.js", fileToolCard, "toolgroup.js", "uistate.js", "stick.js",
		"pageblocks.js", "pagesend.js", "plain.js", "reconcile.js", "questioncard.js", "approvals.js", "chatview.js", "chatsession.js"})
	args := make([]string, 0, 1+len(files))
	args = append(args, filepath.Join("testdata", "questionplace", "run.js"))
	for _, f := range files {
		args = append(args, filepath.Join("static", f))
	}
	out, err := exec.CommandContext(t.Context(), node, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
