package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// diskwarn.js decides the one banner line that warns of a computer that is
// almost out of disk space. testdata/diskwarn/run.js drives it.
func TestDiskWarnScript(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out, err := exec.CommandContext(t.Context(), node, filepath.Join("testdata", "diskwarn", "run.js"), filepath.Join("static", "diskwarn.js")).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
