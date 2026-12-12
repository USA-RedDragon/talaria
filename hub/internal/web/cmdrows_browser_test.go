package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// A slash command, its output and a lifecycle notice are rows Hermes stores
// (authorship slash_command / lifecycle_notice, never the user's), so a reload
// draws them as it did live, in send order, and none is a plain user bubble.
// testdata/cmdrows/run.js drives the real page in headless Chrome.
func TestStoredCommandRowsSurviveReload(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bin := chromePath(t)
	e := setup(t)
	by := func(kind, out string) map[string]any {
		m := gatewaytest.Authored("hermes", kind)
		if out != "" {
			m["output"] = out
		}
		return m
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "cmdrows", Title: "Command rows", Live: true, StartedAt: 900, Messages: []map[string]any{
		{kRole: roleUser, kText: "first question", keyDisplayMeta: gatewaytest.Authored("user", ""), kTimestamp: 1764540000.0},
		{kRole: roleAssistant, kText: "first answer", kTimestamp: 1764540001.0},
		{kRole: roleUser, kText: "/compress", keyDisplayKind: "slash_command", keyDisplayMeta: by("slash_command", "Compressed: 900 tokens to 120"), kTimestamp: 1764540100.0},
		{kRole: roleUser, kText: "second question", keyDisplayMeta: gatewaytest.Authored("user", ""), kTimestamp: 1764540200.0},
		{kRole: roleUser, kText: "The model declined to respond to this request (safety refusal).", keyDisplayKind: "lifecycle_notice", keyDisplayMeta: by("lifecycle_notice", ""), kTimestamp: 1764540201.0},
		{kRole: roleUser, kText: "/goal clear", keyDisplayKind: "slash_command", keyDisplayMeta: by("slash_command", "Goal cleared"), kTimestamp: 1764540300.0},
		{kRole: roleUser, kText: "last question", keyDisplayMeta: gatewaytest.Authored("user", ""), kTimestamp: 1764540400.0},
	}})
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "cmdrows", "run.js"), bin, e.url, t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
