package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// Opening a chat asks for the list, the backends, the places, the rewound
// groups, the plan and the activity once each, not once per trigger.
// testdata/chatopen/run.js counts the page's requests in headless Chrome.
func TestChatOpenAsksOnceChrome(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bin := chromePath(t)
	e := setupComputers(t)
	e.gw.AddSession(&gatewaytest.Session{ID: "o1", Title: "Open chat", Live: true, StartedAt: 950,
		Messages: []map[string]any{{kRole: roleUser, kText: textHello}, {kRole: roleAssistant, kText: textHiThere}}})
	out, err := browserCmd(t.Context(), t, node, filepath.Join("testdata", "chatopen", "run.js"), bin, e.url, t.TempDir()).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
