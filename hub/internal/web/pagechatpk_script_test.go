package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// pagechat.js adds the Passkeys button to the page chat header: a key between
// New page chat and the sidebar button, a Passkeys header with an x, and the
// messages that tell the extension page to draw its list. testdata/pagechatpk
// runs it against a small fake DOM.
func TestPageChatPasskeysScript(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	out, err := exec.CommandContext(t.Context(), node, filepath.Join("testdata", "pagechatpk", "run.js"),
		filepath.Join("static", "pagechat.js"), filepath.Join("static", "icons.js"), filepath.Join("testdata", "fakedom.js")).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
