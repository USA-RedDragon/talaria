package web_test

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

// A reply with several MEDIA page lines shows one card per line, where the
// line was, and a later reply that names a page again shows its card
// again; testdata/multicard/run.js drives the real page in headless
// Chrome. It skips where node or Chrome is missing. MULTICARD_SHOT is a
// path prefix for screenshots.
func TestEveryMediaPageLineGetsItsCard(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	chrome := chromePath(t)
	e := setupWith(t, func(cfg *config.Config, _ *web.Options, _ *store.Store) {
		cfg.Backends[0].MediaRoots = []string{"/opt/data/hermes/cache"}
	})
	dir := "/opt/data/hermes/cache/pages/hermes-device/mc1/"
	files := []string{dir + "page-aaaaaaaaaaaaaaa1.html", dir + "page-aaaaaaaaaaaaaaa2.html", dir + "page-aaaaaaaaaaaaaaa3.html"}
	titles := []string{"Profiles", titleCompanion, "Warnings"}
	msgs := make([]map[string]any, 0, 1+2*len(files)+3)
	msgs = append(msgs, map[string]any{kRole: roleUser, kText: "make three mockups"})
	for i, f := range files {
		e.gw.SetFile(f, []byte("<!doctype html><title>"+titles[i]+"</title><p>x</p>"))
		id := "c" + string(rune('1'+i))
		result := `{"ok": true, "path": "` + f + `", "bytes": 49, "title": "` + titles[i] + `", "show_user": "MEDIA:` + f + `"}`
		msgs = append(msgs,
			map[string]any{kRole: roleAssistant, kText: "", kCalls: []map[string]any{{"id": id, fnKey: map[string]any{fieldName: toolPagePublish, ilArgs: `{"path": "/home/u/p.html"}`}}}},
			map[string]any{kRole: stepTool, kCallID: id, fieldContent: result})
	}
	msgs = append(msgs,
		map[string]any{kRole: roleAssistant, kText: "Here are the three mockups.\n\nProfiles intro.\nMEDIA:" + files[0] + "\n\nCompanion intro.\nMEDIA:" + files[1] + "\n\nWarnings intro:\nMEDIA:" + files[2]},
		map[string]any{kRole: roleUser, kText: "show the second again"},
		map[string]any{kRole: roleAssistant, kText: "Again, the companion page:\nMEDIA:" + files[1]})
	e.gw.AddSession(&gatewaytest.Session{ID: "mc1", Title: "Many pages", Live: true, StartedAt: 900, Messages: msgs})
	prof := t.TempDir()
	out, err := browserCmd(t.Context(), t, node, filepath.Join("testdata", "multicard", "run.js"), chrome, e.url, prof).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
