package web_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/device"
	"github.com/USA-RedDragon/talaria/hub/internal/device/devicetest"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/insights"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

const (
	pathWorktree   = "/home/alice/.cache/hx-leftovers"
	pathOutBin     = "/home/alice/Projects/relift/out.bin"
	pathScratch    = "/home/alice/.cache/hx-pyexec/scratch"
	pathNotes      = "/home/alice/Projects/relift/notes.tmp"
	pathDmrgo      = "/home/alice/Projects/dmrgo/.worktrees/fix-ts"
	mib            = 1 << 20
	chatRoot       = "s1-root"
	userKeep       = "keep"
	actionHandOver = "hand_over"
)

type delBody struct {
	Chat string `json:"chat"`
	Path string `json:"path"`
}

type keepBody struct {
	Chat  string   `json:"chat"`
	Paths []string `json:"paths"`
}

// setupLeftovers is a hub whose backend pc has the fake device plugin's
// leftovers routes, read through the real insights service.
func setupLeftovers(t *testing.T) (*hubEnv, *devicetest.Plugin) {
	t.Helper()
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	pub, _ := key.Public().(ed25519.PublicKey)
	var e *hubEnv
	var lk sync.RWMutex
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		b := cfg.Backends[0]
		d := gateway.NewDialer(gateway.Credentials{BaseURL: b.URL, Provider: providerBasic, Username: b.Username, Password: b.Password})
		opts.Insights = insights.New(insights.Options{Access: lateAccess{&e, &lk}, Requesters: map[string]device.Requester{"pc": d}})
		opts.Files = fakeFiles{}
	})
	return e, devicetest.NewPlugin(e.gw, "pc", pub)
}

// leftoverFixture is s1's end-of-task leftovers (two decided, one the
// user kept) and the leftovers of chat s2.
func leftoverFixture(now time.Time) []devicetest.Leftover {
	at := func(d time.Duration) float64 { return float64(now.Add(-d).Unix()) }
	kept := userKeep
	return []devicetest.Leftover{
		{Chat: chatRoot, SessionID: "s1", Sessions: []string{"s1"}, ChatTitle: titleBuild, Path: pathWorktree, Dir: true, Size: 1288 * mib,
			Time: at(3 * time.Hour), By: "sa-0-32c7822c", ByName: "Build file tracking and the end-of-task card for agent leftovers",
			Tool: toolTerminal, Command: "git worktree add " + pathWorktree, Machine: pcName,
			Decision: &devicetest.LeftoverDecision{Action: actionHandOver, Reason: "The worktree holds the unpushed patch series."}},
		{Chat: chatRoot, SessionID: "s1", ChatTitle: titleBuild, Path: pathOutBin, Size: 18 * mib, Time: at(40 * time.Minute),
			By: chatRoot, Tool: "write_file", Machine: pcName,
			Decision: &devicetest.LeftoverDecision{Action: actionHandOver, Reason: "Looks like a test output, but the task asked for a binary."}},
		{Chat: chatRoot, SessionID: "s1", ChatTitle: titleBuild, Path: pathScratch, Dir: true, Size: 2516582, Time: at(3 * time.Hour),
			By: "sa-1-9be41d07", ByName: "", Tool: toolTerminal, Command: "mkdir -p " + pathScratch, Machine: pcName,
			Decision: &devicetest.LeftoverDecision{Action: actionHandOver, Reason: "Pytest fixtures the next run reuses."}},
		{Chat: chatRoot, SessionID: "s1", ChatTitle: titleBuild, Path: pathNotes, Size: 4096, Time: at(20 * 24 * time.Hour),
			By: chatRoot, Tool: "write_file", Machine: pcName, User: &kept},
		{Chat: "s2", SessionID: "s2", ChatTitle: "dmrgo", Path: pathDmrgo, Dir: true, Size: 610 * mib, Time: at(9 * 24 * time.Hour),
			By: "sa-2-4d10aa07", ByName: "Fix the TypeScript build", Tool: toolTerminal, Command: "git worktree add .worktrees/fix-ts", Machine: "the Hermes server"},
	}
}

func TestLeftoversAPI(t *testing.T) {
	t.Parallel()
	e, plugin := setupLeftovers(t)
	plugin.SetLeftovers(leftoverFixture(time.Now()))
	plugin.RefuseLeftover(pathScratch, pathScratch+" holds the chat's own folder")
	c := client(t)
	if resp, _ := get(t, c, e.url+"/api/leftovers"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("leftovers without login = %d", resp.StatusCode)
	}
	m := login(t, e, c)
	if _, body := get(t, c, e.url+"/api/me"); !strings.Contains(body, `"leftovers":true`) {
		t.Fatalf("me = %s", body)
	}

	var all hub.LeftoverReport
	if code := apiJSON(t, c, http.MethodGet, e.url+"/api/leftovers", "", nil, &all); code != http.StatusOK || len(all.Items) != 5 {
		t.Fatalf("all = %d %+v", code, all)
	}
	if all.Items[0].Path != pathWorktree || all.Items[1].Path != pathDmrgo || all.Items[0].BackendID != "pc" ||
		all.TotalSize != 1288*mib+610*mib+18*mib+2516582+4096 || all.Items[4].User != userKeep {
		t.Fatalf("order or fields = %+v", all)
	}
	// Handed over: the user decides, so nothing is kept. Kept by the user: user.
	if all.Items[0].Kept != "" || all.Items[1].Kept != "" || all.Items[4].Kept != hub.KeptByUser {
		t.Fatalf("kept = %q %q %q", all.Items[0].Kept, all.Items[1].Kept, all.Items[4].Kept)
	}

	var one hub.LeftoverReport
	if code := apiJSON(t, c, http.MethodGet, e.url+"/api/leftovers/pc?session=s1", "", nil, &one); code != http.StatusOK || len(one.Items) != 4 {
		t.Fatalf("s1 = %d %+v", code, one)
	}
	if code := apiJSON(t, c, http.MethodGet, e.url+"/api/leftovers/pc", "", nil, nil); code != http.StatusBadRequest {
		t.Fatalf("no session = %d", code)
	}
	if code := apiJSON(t, c, http.MethodGet, e.url+"/api/leftovers/home?session=s1", "", nil, nil); code != http.StatusForbidden {
		t.Fatalf("a backend alice may not use = %d", code)
	}

	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/leftovers/pc/delete", "", delBody{chatRoot, pathOutBin}, nil); code != http.StatusForbidden {
		t.Fatalf("delete without CSRF = %d", code)
	}
	var out map[string]any
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/leftovers/pc/delete", m.CSRF, delBody{chatRoot, pathOutBin}, &out); code != http.StatusOK || out["deleted"] != true {
		t.Fatalf("delete = %d %v", code, out)
	}
	out = nil
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/leftovers/pc/delete", m.CSRF, delBody{chatRoot, pathOutBin}, &out); code != http.StatusNotFound {
		t.Fatalf("delete again = %d %v", code, out)
	}
	out = nil
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/leftovers/pc/delete", m.CSRF, delBody{chatRoot, pathScratch}, &out); code != http.StatusUnprocessableEntity ||
		!strings.Contains(errText(out), "holds the chat's own folder") {
		t.Fatalf("refused delete = %d %v", code, out)
	}
	plugin.LeftoverOffline("s2")
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/leftovers/pc/delete", m.CSRF, delBody{"s2", pathDmrgo}, nil); code != http.StatusConflict {
		t.Fatalf("offline delete = %d", code)
	}
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/leftovers/pc/delete", m.CSRF, delBody{Chat: "s2"}, nil); code != http.StatusBadRequest {
		t.Fatalf("delete without path = %d", code)
	}

	var kept struct {
		Kept []string `json:"kept"`
	}
	if code := apiJSON(t, c, http.MethodPost, e.url+"/api/leftovers/pc/keep", m.CSRF, keepBody{chatRoot, []string{pathWorktree}}, &kept); code != http.StatusOK ||
		len(kept.Kept) != 1 || kept.Kept[0] != pathWorktree {
		t.Fatalf("keep = %d %+v", code, kept)
	}
	one = hub.LeftoverReport{}
	apiJSON(t, c, http.MethodGet, e.url+"/api/leftovers/pc?session=s1", "", nil, &one)
	if len(one.Items) != 3 || one.Items[0].User != userKeep {
		t.Fatalf("after delete and keep = %+v", one)
	}
}

// A hub whose insights cannot list leftovers says so, and /api/me hides
// the page.
func TestLeftoversAPIOff(t *testing.T) {
	t.Parallel()
	e := setupWith(t, func(_ *config.Config, opts *web.Options, _ *store.Store) { opts.Insights = fakeInsights{} })
	c := client(t)
	login(t, e, c)
	if _, body := get(t, c, e.url+"/api/me"); !strings.Contains(body, `"leftovers":false`) {
		t.Fatalf("me = %s", body)
	}
	if resp, _ := get(t, c, e.url+"/api/leftovers"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("leftovers = %d", resp.StatusCode)
	}
}
