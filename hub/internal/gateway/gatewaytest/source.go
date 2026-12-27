package gatewaytest

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
)

// HermesSource returns the Hermes checkout named by HERMES_AGENT_SRC (default
// ~/.hermes/hermes-agent) for the tests that check Hermes source lines. The
// checkout must contain marker and be at HERMES_AGENT_REVISION if set, otherwise
// at HERMES_AGENT_VERSION. The default version is gateway.HermesVersion, which
// also accepts its talaria-agent tags. Use an exact tag to check a candidate.
// Without HERMES_AGENT_SRC, a missing checkout skips the test. With it, a
// checkout that lacks marker fails, so a Hermes release that moves the file
// cannot pass by skipping.
func HermesSource(t *testing.T, marker string) string {
	t.Helper()
	src, explicit := os.LookupEnv("HERMES_AGENT_SRC")
	if src == "" {
		explicit = false
		home, _ := os.UserHomeDir()
		src = filepath.Join(home, ".hermes", "hermes-agent")
	}
	if _, err := os.Stat(filepath.Join(src, marker)); err != nil {
		if explicit {
			t.Fatalf("Hermes checkout at %s has no %s: %v", src, marker, err)
		}
		t.Skipf("no Hermes checkout at %s", src)
	}
	if want := os.Getenv("HERMES_AGENT_REVISION"); want != "" {
		out, err := exec.CommandContext(t.Context(), "git", "-C", src, "rev-parse", "--verify", "HEAD").Output()
		if err != nil {
			t.Fatalf("read Hermes checkout revision at %s: %v", src, err)
		}
		if have := strings.TrimSpace(string(out)); have != want {
			t.Fatalf("Hermes checkout at %s is %s, want %s", src, have, want)
		}
		return src
	}
	want := os.Getenv("HERMES_AGENT_VERSION")
	if want == "" {
		want = gateway.HermesVersion
	}
	versions := sourceVersions(t, src)
	for _, v := range versions {
		if versionMatches(v, want) {
			return src
		}
	}
	t.Fatalf("Hermes checkout at %s is %q, want %s (gateway.HermesVersion is %s)", src, versions, want, gateway.HermesVersion)
	return ""
}

// releaseSuffix is the talaria-agent tag suffix after the Hermes release it
// is built on: v0.23.5-t5 is the fifth talaria build of v0.23.5.
var releaseSuffix = regexp.MustCompile(`-t[0-9]+$`)

// versionMatches reports whether a checkout at have is the version want names.
// A release (v0.23.5) matches its talaria-agent tags (v0.23.5-t5); a tag matches
// only itself.
func versionMatches(have, want string) bool {
	return have != "" && (have == want || releaseSuffix.ReplaceAllString(have, "") == want)
}

// Two builds can tag the same commit. git describe picks just one, not
// necessarily the exact tag CI cloned. Check every tag pointing at HEAD.
func sourceVersions(t *testing.T, src string) []string {
	t.Helper()
	if out, err := exec.CommandContext(t.Context(), "git", "-C", src, "tag", "--points-at", "HEAD").Output(); err == nil {
		return strings.Fields(string(out))
	}
	// An installed tree without git has a release stamp, not a build tag.
	b, err := os.ReadFile(filepath.Join(src, "install-stamp.json"))
	if err != nil {
		return nil
	}
	var stamp struct {
		BaseVersion string `json:"baseVersion"`
		Distance    int    `json:"distance"`
		Dirty       bool   `json:"dirty"`
	}
	if json.Unmarshal(b, &stamp) == nil && stamp.BaseVersion != "" && stamp.Distance == 0 && !stamp.Dirty {
		return []string{"v" + stamp.BaseVersion}
	}
	return nil
}
