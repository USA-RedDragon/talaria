package firefox_test

import (
	"os/exec"
	"testing"
)

// TestFramesLogic runs the unit tests of the frame addressing in
// background.js (frames_test.js) with Node's test runner. It is skipped where node is not installed.
func TestFramesLogic(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out, err := exec.CommandContext(t.Context(), node, "--test", "frames_test.js").CombinedOutput()
	if err != nil {
		t.Fatalf("node --test frames_test.js: %v\n%s", err, out)
	}
}
