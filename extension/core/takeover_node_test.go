package firefox_test

import (
	"os/exec"
	"testing"
)

// TestTakeoverLogic runs takeover_test.js with Node's test runner: the hello
// says how the browser installed the extension, and an extension that
// another browser displaced comes back by itself on standby. It is skipped
// where node is not installed.
func TestTakeoverLogic(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out, err := exec.CommandContext(t.Context(), node, "--test", "takeover_test.js").CombinedOutput()
	if err != nil {
		t.Fatalf("node --test takeover_test.js: %v\n%s", err, out)
	}
}
