package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// profiles.js writes the text the main model reads for a chat on Auto, a
// profile's summary line and the Subagents choice words from route data;
// testdata/profilestext/run.js checks them.
func TestProfilesScript(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out, err := exec.CommandContext(t.Context(), node, filepath.Join("testdata", "profilestext", "run.js"), filepath.Join("static", "profiles.js")).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
