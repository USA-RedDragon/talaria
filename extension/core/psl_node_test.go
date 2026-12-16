package firefox_test

import (
	"os/exec"
	"testing"
)

// TestPublicSuffixLogic runs the unit tests of psl.js (psl_test.js) with
// Node's test runner: a host's registrable domain follows the Public Suffix
// List, private domains such as github.io included. It is skipped where node
// is not installed.
func TestPublicSuffixLogic(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out, err := exec.CommandContext(t.Context(), node, "--test", "psl_test.js").CombinedOutput()
	if err != nil {
		t.Fatalf("node --test psl_test.js: %v\n%s", err, out)
	}
}
