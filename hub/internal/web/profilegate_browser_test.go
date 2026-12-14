package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// The hub offers Settings > Profiles and Subagent routes only for a backend
// whose plugin says it backs them: its settings answer holds a profiles
// array. An older plugin (the one before profiles, answering the routes
// alone, or answering nothing) gets neither tab, for any user.
func runProfileGate(t *testing.T, e *hubEnv, expect string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "profilegate", "run.js"), chromePath(t), e.url, t.TempDir(), expect)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", expect, err, out)
	}
}

func TestProfileTabsShownForAPluginWithProfilesChrome(t *testing.T) {
	t.Parallel()
	e, _ := profilesEnvWith(t, fakeOpts{})
	e.is.as("sub-bob", userBob, "family")
	runProfileGate(t, e, "shown")
}

func TestProfileTabsHiddenForAPluginWithRoutesOnlyChrome(t *testing.T) {
	t.Parallel()
	e, _ := profilesEnvWith(t, fakeOpts{routesOnly: true})
	e.is.as("sub-bob", userBob, "family")
	runProfileGate(t, e, "hidden")
}

func TestProfileTabsHiddenForAPluginWithoutSettingsChrome(t *testing.T) {
	t.Parallel()
	e, _ := profilesEnvWith(t, fakeOpts{old: true})
	e.is.as("sub-bob", userBob, "family")
	runProfileGate(t, e, "hidden")
}
