package gatewaytest_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

func TestHermesSourceAcceptsExactUntaggedRevision(t *testing.T) {
	src := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Dir = src
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--quiet")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--quiet", "--allow-empty", "-m", "fixture")
	if err := os.WriteFile(filepath.Join(src, "marker"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HERMES_AGENT_SRC", src)
	t.Setenv("HERMES_AGENT_VERSION", "v0.23.5-t181")
	t.Setenv("HERMES_AGENT_REVISION", git("rev-parse", "HEAD"))
	if got := gatewaytest.HermesSource(t, "marker"); got != src {
		t.Fatalf("source = %q, want %q", got, src)
	}
}
