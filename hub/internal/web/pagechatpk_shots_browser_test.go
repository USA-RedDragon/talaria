package web_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// PKPOPUP_SHOTS=dir saves the toolbar popup's Passkeys view in every state, light and
// dark, at the popup's own size, next to the approved mockup's render of the
// same state (PKPOPUP_MOCKUP is the mockup's HTML file). The popup is the
// extension's real page framing the hub's real /pagechat; only the browser
// API is stubbed. Without PKPOPUP_SHOTS the test does not run.
func TestPageChatPasskeyShots(t *testing.T) {
	t.Parallel()
	shots := os.Getenv("PKPOPUP_SHOTS")
	if shots == "" {
		t.Skip("PKPOPUP_SHOTS is not set")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bin := chromePath(t)
	e := setup(t)
	core, err := filepath.Abs(filepath.Join("..", "..", "..", "extension", "core"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "pagechatpkshots", "run.js"), bin, e.url, t.TempDir(), core, os.Getenv("PKPOPUP_MOCKUP"))
	cmd.Env = append(os.Environ(), "PKPOPUP_SHOTS="+shots)
	if out, err := cmd.CombinedOutput(); err != nil || os.Getenv("PKPOPUP_MEASURE") != "" {
		t.Logf("%s", out)
		if err == nil {
			return
		}
		t.Fatalf("%v\n%s", err, out)
	}
}
