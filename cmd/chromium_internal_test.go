package cmd

import (
	"strings"
	"testing"
)

func TestChromiumTarget(t *testing.T) {
	t.Parallel()
	version, out := extensionVersion(t, "2.8.5", "--target", "chromium")
	if version != "2.8.5" || !strings.Contains(out, "fixture") {
		t.Fatalf("version %s: %s", version, out)
	}
}
