package firefox_test

import (
	"os/exec"
	"testing"
)

// TestSettleLogic runs the unit tests of settleNav and the sign-in click check in
// background.js (settle_test.js) with Node's test runner. It is skipped where node is not installed.
func TestSettleLogic(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out, err := exec.CommandContext(t.Context(), node, "--test", "settle_test.js").CombinedOutput()
	if err != nil {
		t.Fatalf("node --test settle_test.js: %v\n%s", err, out)
	}
}
