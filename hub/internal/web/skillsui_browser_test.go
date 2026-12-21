package web_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/agentcfg/agentcfgtest"
)

// Settings > Skills and tools > Skills in the real page, as two people of one
// hub. testdata/skillsui/run.js runs as alice (agent admin of pc, with the
// sample skills): it opens a skill and a linked file, edits and saves it,
// exports it in both formats, shares it with bob, writes a new skill (live
// checks, then Save) and deletes it, and drafts one with the agent. Then it
// runs as bob (agent admin of home): he imports both of the files alice's
// page downloaded and accepts her share. Chrome runs as a 390 px phone,
// Firefox as a 1280 px desktop. SKILLS_SHOTS=dir makes the Chrome run save
// the ten screens at 390 and 1280 px, light and dark.
func TestSkillPagesChrome(t *testing.T) {
	t.Parallel()
	skillPages(t, chromePath(t))
}

func TestSkillPagesFirefox(t *testing.T) {
	t.Parallel()
	skillPages(t, firefoxPath(t))
}

func TestSkillsTabClickDuringDiscoveryChrome(t *testing.T) {
	t.Parallel()
	skillsTabClickDuringDiscovery(t, chromePath(t))
}

func TestSkillsTabClickDuringDiscoveryFirefox(t *testing.T) {
	t.Parallel()
	skillsTabClickDuringDiscovery(t, firefoxPath(t))
}

func skillsTabClickDuringDiscovery(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setupSkills(t)
	e.is.as("sub-alice", userAlice, "admins")
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "skillsui", "run.js"), bin, e.url, t.TempDir(), "tab-discovery")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

// A person who is no agent admin (agent.admins unset, so only the first user is
// one) gets a Skills tab with what others shared, and accepting installs it in
// their own agent.
func TestSharedSkillsMemberChrome(t *testing.T) {
	t.Parallel()
	sharedSkillsMember(t, chromePath(t))
}

func TestSharedSkillsMemberFirefox(t *testing.T) {
	t.Parallel()
	sharedSkillsMember(t, firefoxPath(t))
}

func sharedSkillsMember(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setupSkillsAdmins(t, nil)
	id := aliceShares(t, e, nil)
	e.is.as("sub-bob", userBob, "family")
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "skillsui", "run.js"), bin, e.url, t.TempDir(), "member", t.TempDir())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("member: %v\n%s", err, out)
	}
	var got map[string]any
	e.home.Edit(func(a *agentcfgtest.Agent) {
		for _, s := range a.Skills {
			if s[fieldName] == invoice {
				got = s
			}
		}
	})
	if got == nil || got["source"] != userAlice || got[keyEnabled] != false {
		t.Fatalf("bob's accepted skill (share %s) = %v", id, got)
	}
}

// releaseNotesMD is a SKILL.md with the parts a reader sees: front matter,
// headings, lists, inline code and a fenced block.
const releaseNotesMD = "---\nname: release-notes\ndescription: Write release notes from merged changes\n---\n\n# Release notes\n\n" +
	"Turn merged pull requests into a short, readable changelog.\n\n## When to use\n\n- The user asks for release notes or a changelog.\n" +
	"- A tag or a date range is given. If neither is, ask for one.\n\n## Steps\n\n1. Run `scripts/check.sh <from-tag>` to list merged changes.\n" +
	"2. Group them as in `references/format.md`.\n\n```bash\nscripts/check.sh v1.4.0 > changes.txt\n```\n"

func skillPages(t *testing.T, bin string) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	e := setupSkills(t)
	e.pc.Edit(func(a *agentcfgtest.Agent) {
		a.SkillBodies[relNotes].Content = releaseNotesMD
		a.Catalog = []map[string]any{
			{fieldName: topicWeather, "description": "Forecasts from a public API", "identifier": "official/weather", "trust_level": "builtin"},
			{fieldName: "open-meteo", "description": "Hourly weather forecast and history", "identifier": "skills-sh/open-meteo", "trust_level": "community"},
		}
	})
	files := t.TempDir()
	run := func(role string) {
		t.Helper()
		cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "skillsui", "run.js"), bin, e.url, t.TempDir(), role, files)
		if shots := os.Getenv("SKILLS_SHOTS"); shots != "" {
			cmd.Env = append(os.Environ(), "SKILLS_SHOTS="+shots)
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v\n%s", role, err, out)
		}
	}
	e.is.as("sub-alice", userAlice, "admins")
	run("sender")

	var saved string
	var deleted, drafted bool
	e.pc.Edit(func(a *agentcfgtest.Agent) {
		if b := a.SkillBodies[relNotes]; b != nil {
			saved = b.Content
		}
		_, kept := a.SkillBodies[invoice]
		deleted = !kept
		_, drafted = a.SkillBodies["weekly-summary"]
	})
	if !strings.Contains(saved, "Check the dates.") {
		t.Fatalf("the edit was not saved: %q", saved)
	}
	if !deleted || drafted {
		t.Fatalf("invoice-check deleted = %v, the draft saved = %v", deleted, drafted)
	}

	e.is.as("sub-bob", userBob, "family")
	run("recipient")

	var got map[string]any
	e.home.Edit(func(a *agentcfgtest.Agent) {
		for _, s := range a.Skills {
			if s[fieldName] == relNotes {
				got = s
			}
		}
	})
	if got == nil || got["provenance"] != provImport || got["source"] != userAlice || got["source_kind"] != roleUser || got[keyEnabled] != false {
		t.Fatalf("bob's accepted skill = %v", got)
	}
}
