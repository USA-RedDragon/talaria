package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// chatsession.js opens a chat at New: a keyset window around the first unread
// row, the New line, paging both ways, Jump to latest and a search outside it.
func TestChatSessionLastReadScript(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	files := withCards(t, append(chatScriptsHead(), "cmdstatus.js", "eventstream.js", "send.js", fileChatView, fileChatSession))
	args := make([]string, 0, 1+len(files))
	args = append(args, filepath.Join("testdata", "chatsession", "lastread.js"))
	for _, f := range files {
		args = append(args, filepath.Join("static", f))
	}
	out, err := exec.CommandContext(t.Context(), node, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
