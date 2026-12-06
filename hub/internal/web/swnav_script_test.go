package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// Firefox 160 and later (Mozilla bug 2095857) keep the previous site's
// "public" Local Network Access address space for a document a service
// worker delivers, so every request of a hub page opened that way is denied
// and the connection drops until a forced reload. The worker therefore
// leaves navigations to the network in Firefox and keeps its offline page
// elsewhere. testdata/swnav/run.js fires navigation events at sw.js.
func TestWorkerLeavesFirefoxNavigationsToTheNetwork(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out, err := exec.CommandContext(t.Context(), node, filepath.Join("testdata", "swnav", "run.js"), filepath.Join("static", "sw.js")).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
