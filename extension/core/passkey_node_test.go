package firefox_test

import (
	"os/exec"
	"testing"
)

// TestPasskeyLogic runs the passkey library, authenticator and vault sync
// tests with Node's test runner. It is skipped where node is not installed.
func TestPasskeyLogic(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	for _, file := range []string{"passkey/authn_test.js", "passkey/sync_test.js", "passkey/bg_test.js", "passkey/popup_test.js"} {
		out, err := exec.CommandContext(t.Context(), node, "--test", file).CombinedOutput()
		if err != nil {
			t.Fatalf("node --test %s: %v\n%s", file, err, out)
		}
	}
}
