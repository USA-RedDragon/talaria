package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// A goal continuation shows one card with its text.
func TestGoalContinuationOneCardScript(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	files := withCards(t, append(chatScriptsHead(), "cmdstatus.js", "eventstream.js", "send.js", fileChatView, fileChatSession))
	args := make([]string, 0, 1+len(files))
	args = append(args, filepath.Join("testdata", "goaldup", "run.js"))
	for _, f := range files {
		args = append(args, filepath.Join("static", f))
	}
	out, err := exec.CommandContext(t.Context(), node, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if testing.Verbose() {
		t.Logf("%s", out)
	}
}
