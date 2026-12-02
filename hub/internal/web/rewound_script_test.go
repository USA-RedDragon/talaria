package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// msgacts.js reads a chat's rewound groups once while a read is in flight,
// however often the chat is drawn again.
func TestRewoundReadOnceScript(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out, err := exec.CommandContext(t.Context(), node, filepath.Join("testdata", "rewound", "run.js"), filepath.Join("static", "msgacts.js")).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
