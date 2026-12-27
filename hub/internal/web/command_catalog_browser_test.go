package web_test

import (
	"net/http"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

func TestCommandCatalogRefreshOnOpen(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	bin := chromePath(t)
	e := setup(t)
	const skill = "/my-new-skill"
	routes := http.NewServeMux()
	routes.HandleFunc("POST /fixture/skill", func(w http.ResponseWriter, r *http.Request) {
		catalog := gatewaytest.Catalog()
		if desc := r.URL.Query().Get("description"); desc != "" {
			pairs, pairsOK := catalog["pairs"].([][]string)
			skills, skillsOK := catalog["skills"].(map[string]any)
			if !pairsOK || !skillsOK {
				http.Error(w, "invalid fixture catalog", http.StatusInternalServerError)
				return
			}
			catalog["pairs"] = append(pairs, []string{skill, desc})
			skills[skill] = map[string]any{}
		}
		e.gw.SetCommandCatalog(catalog)
		w.WriteHeader(http.StatusNoContent)
	})
	routes.Handle("/", e.ui.Handler())
	e.front.to(routes)
	out, err := browserCmd(t.Context(), t, node, filepath.Join("testdata", "commandcatalog", "browser.js"), bin, e.url, t.TempDir()).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	count := 0
	for _, c := range e.gw.Calls() {
		if c.Method == gateway.MethodCommandsCatalog {
			count++
		}
	}
	if count != 4 {
		t.Fatalf("catalog requests = %d, want one per open", count)
	}
}
