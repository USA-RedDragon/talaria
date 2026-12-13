package web_test

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

// The Companion as a chat, in the real page: its line above Pinned in the
// chat list, its notes with their Why footer and actions, a reply that forks
// a chat from a note, the chip that retargets it, and the header menu.
// testdata/companion/run.js drives it in Chrome (CMP_SHOTS=dir saves
// screenshots at 390 and 1280 px, light and dark) and in Firefox.
func TestCompanionChrome(t *testing.T)  { t.Parallel(); companionUI(t, chromePath(t), false) }
func TestCompanionFirefox(t *testing.T) { t.Parallel(); companionUI(t, firefoxPath(t), false) }

// Before the first note the line says so and the chat shows the welcome.
// A Hermes that does not report the new settings keeps them in the header menu and has no tab.
func TestCompanionLegacyHermesChrome(t *testing.T) {
	t.Parallel()
	companionUI(t, chromePath(t), false, "legacy")
}

// Hermes t86 reads the new settings but its companion.settings refuses them: the tab must not
// show (the header panel stays), whatever companion.state reads.
func TestCompanionReadsButCannotWriteKeepsTheHeaderPanelChrome(t *testing.T) {
	t.Parallel()
	companionUI(t, chromePath(t), false, "t86")
}

// A write the Hermes refuses after the tab showed reads plainly in the section, and the switch
// goes back to what is saved.
func TestCompanionRefusedSaveReadsPlainAndTheSwitchSnapsBackChrome(t *testing.T) {
	t.Parallel()
	companionUI(t, chromePath(t), false, "refused")
}

func TestCompanionEmptyChrome(t *testing.T)  { t.Parallel(); companionUI(t, chromePath(t), true) }
func TestCompanionEmptyFirefox(t *testing.T) { t.Parallel(); companionUI(t, firefoxPath(t), true) }

// A hub whose agent has no Companion shows no line.
func TestCompanionAbsentChrome(t *testing.T) {
	t.Parallel()
	bin := chromePath(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	e.gw.NoCompanionSupport()
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", cmpID, "run.js"), bin, e.url, t.TempDir(), "absent")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func companionUI(t *testing.T, bin string, empty bool, variant ...string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setup(t)
	const modeEmpty = "empty"
	mode := "full"
	if empty {
		mode = modeEmpty
		e.gw.AddSession(&gatewaytest.Session{ID: cmpID, Title: titleCompanion, Live: true, StartedAt: 800})
		e.gw.SetCompanion(gatewaytest.Companion{Settings: gateway.CompanionSettings{DailyCap: 3, ActiveStartHour: 8, ActiveEndHour: 21, Timezone: cmpZone}})
	} else {
		companionFixture(e)
		if len(variant) > 0 {
			// Hermes before the new settings reports none of them.
			mode = variant[0]
			switch mode {
			case "legacy":
				e.gw.SetCompanion(gatewaytest.Companion{Threads: []gateway.CompanionThread{{ID: "t1", Title: "Pi order arrives Tue", Sub: "from pi-cluster"}},
					Interests: []string{"Re:Zero light novels"}, Quiet: []string{"Sports scores"},
					Settings: gateway.CompanionSettings{DailyCap: 3, ActiveStartHour: 8, ActiveEndHour: 21, Timezone: cmpZone}, SentToday: 2, Watching: 1})
			case "t86":
				// Shaped like the real t86: reads every new field, refuses to write them, reports no writable keys.
				c := companionFull()
				c.Settings.Writable = nil
				c.RejectKeys = []string{"enabled", "digest_time", "min_gap_hours", "sources", "user_name", "github_user", "covered_add", "covered_remove"}
				e.gw.SetCompanion(c)
				mode = "legacy"
			case "refused":
				c := companionFull()
				c.RejectKeys = []string{"enabled", "digest_time"}
				e.gw.SetCompanion(c)
			}
		}
		// The Companion has a note newer than anything the user has read.
		e.gw.AddSession(&gatewaytest.Session{ID: "p1", Title: "rezero-theories", Live: true, StartedAt: 700,
			Messages: []map[string]any{{kRole: roleUser, kText: "hi"}, {kRole: roleAssistant, kText: textHello}}})
		e.gw.AddSession(&gatewaytest.Session{ID: "p2", Title: "home-cluster", Live: true, StartedAt: 650,
			Messages: []map[string]any{{kRole: roleUser, kText: "hi"}, {kRole: roleAssistant, kText: textHello}}})
		e.gw.AddSession(&gatewaytest.Session{ID: "r1", Title: "Switch recomp notes", Live: true, StartedAt: 600,
			Messages: []map[string]any{{kRole: roleUser, kText: "hi"}, {kRole: roleAssistant, kText: textHello}}})
		c := client(t)
		m := login(t, e, c)
		for _, id := range []string{"p1", "p2"} {
			if s := apiJSON(t, c, http.MethodPost, e.url+"/api/sessions/pc/"+id+"/pin", m.CSRF, map[string]bool{keyPinned: true}, nil); s != http.StatusNoContent {
				t.Fatalf("pin %s = %d", id, s)
			}
		}
	}
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", cmpID, "run.js"), bin, e.url, t.TempDir(), mode)
	if shots := os.Getenv("CMP_SHOTS"); shots != "" {
		cmd.Env = append(os.Environ(), "CMP_SHOTS="+shots)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if empty || len(variant) > 0 {
		return
	}
	// The run changed the Companion's settings in Settings, Companion.
	if got := e.gw.CompanionSettings(); got.DailyCap != 5 || got.DigestTime != timeDigest || got.UserName != "Alice B" ||
		got.Enabled == nil || !*got.Enabled || got.Sources["hn"] || !slices.Contains(got.Covered, "chess") {
		t.Fatalf("settings after the menu = %+v", got)
	}
	// Every send went to a forked or fresh chat, never to the Companion.
	if s, _ := e.gw.Session(cmpID); len(s.Messages) != 2 {
		t.Fatalf("the Companion's rows = %d, want only its two notes", len(s.Messages))
	}
}
