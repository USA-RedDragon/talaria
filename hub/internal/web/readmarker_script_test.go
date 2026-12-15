package web_test

import (
	"os/exec"
	"testing"
)

func TestReadMarkerScript(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	if out, err := exec.CommandContext(t.Context(), node, "testdata/readmarker/run.js").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
