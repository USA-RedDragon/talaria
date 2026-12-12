package origin_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/origin"
)

type wantNotice struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
}

type testCase struct {
	Name string     `json:"name"`
	Row  origin.Row `json:"row"`
	Want struct {
		Show   string      `json:"show"`
		Text   string      `json:"text"`
		Why    string      `json:"why"`
		Notice *wantNotice `json:"notice"`
		// TypedText is the text of the same row sent with a client
		// submission ID, when notes are cut from it.
		TypedText *string `json:"typed_text"`
		// After holds the titles of the cards that follow the bubble.
		After []string `json:"after"`
	} `json:"want"`
}

func loadCases(t *testing.T) []testCase {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases []testCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

func TestClassify(t *testing.T) {
	t.Parallel()
	for _, c := range loadCases(t) {
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			got := origin.Classify(c.Row)
			if got.Show != c.Want.Show || got.Text != c.Want.Text || got.Why != c.Want.Why {
				t.Fatalf("got show %q text %q why %q, want show %q text %q why %q",
					got.Show, got.Text, got.Why, c.Want.Show, c.Want.Text, c.Want.Why)
			}
			titles := make([]string, 0, len(got.After))
			for _, n := range got.After {
				titles = append(titles, n.Title)
			}
			if !slices.Equal(titles, c.Want.After) {
				t.Fatalf("got cards after %q, want %q", titles, c.Want.After)
			}
			switch {
			case c.Want.Notice == nil && got.Notice != nil:
				t.Fatalf("got a card %+v, want none", *got.Notice)
			case c.Want.Notice != nil && got.Notice == nil:
				t.Fatalf("got no card, want %+v", *c.Want.Notice)
			case c.Want.Notice != nil && (got.Notice.Kind != c.Want.Notice.Kind || got.Notice.Title != c.Want.Notice.Title):
				t.Fatalf("got card %q %q, want %q %q", got.Notice.Kind, got.Notice.Title, c.Want.Notice.Kind, c.Want.Notice.Title)
			}
		})
	}
}

// TestTypedNeverLost checks that a row shown as the user's bubble keeps
// text, and that no typed row (a client submission ID) is read by its text.
func TestTypedNeverLost(t *testing.T) {
	t.Parallel()
	for _, c := range loadCases(t) {
		r := c.Row
		r.DisplayKind, r.TypedAsk, r.Authorship = "", "", nil
		r.SubmissionID = "web-typed"
		got := origin.Classify(r)
		want := r.Text
		if c.Want.Show == origin.ShowUser && c.Want.Notice != nil && c.Want.Notice.Kind == "compaction" {
			want = c.Want.Text
		}
		if c.Want.TypedText != nil {
			want = *c.Want.TypedText
		}
		if _, wrapped := origin.UnwrapSteer(r.Text); wrapped && c.Want.TypedText == nil {
			want = c.Want.Text
		}
		if got.Show != origin.ShowUser || got.Text != want {
			t.Errorf("%s: a typed send shows as %q %q", c.Name, got.Show, got.Text)
		}
	}
}

func TestFromJSON(t *testing.T) {
	t.Parallel()
	r := origin.FromJSON(json.RawMessage(`{"role":"user","content":[{"type":"text","text":"a"},{"type":"image_url"},{"type":"text","text":"b"}],` +
		`"display_kind":"","display_metadata":"{\"submission_id\":\"web-1\",\"typed_ask\":\"a\"}"}`))
	if r.Text != "a\nb" || r.SubmissionID != "web-1" || r.TypedAsk != "a" {
		t.Fatalf("got %+v", r)
	}
	r = origin.FromJSON(json.RawMessage(`{"text":"x","submission_id":"tg:1","display_metadata":{"display_text":"d"}}`))
	if r.Text != "x" || r.SubmissionID != "tg:1" || r.DisplayText != "d" {
		t.Fatalf("got %+v", r)
	}
	if r.Authorship != nil {
		t.Fatalf("a row without authorship got %+v", r.Authorship)
	}
	r = origin.FromJSON(json.RawMessage(`{"role":"user","content":"go\n\n[Runtime note: x]",` +
		`"display_metadata":"{\"authorship\":{\"by\":\"user\",\"typed_text\":\"go\"}}"}`))
	if r.Authorship == nil || r.Authorship.By != origin.ByUser || !r.Authorship.HasTyped || r.Authorship.TypedText != "go" {
		t.Fatalf("got %+v", r.Authorship)
	}
	if v := origin.Classify(r); v.Show != origin.ShowUser || v.Text != "go" {
		t.Fatalf("got %+v", v)
	}
	// message.start and a pending input carry authorship at the top level.
	r = origin.FromJSON(json.RawMessage(`{"text":"[IMPORTANT: 2 background process results arrived while this session was busy. ` +
		`Treat them as one batch and give one consolidated response; preserve failures and actionable results.]",` +
		`"submission_id":"hub:1","authorship":{"by":"hermes","kind":"batch_header"}}`))
	if v := origin.Classify(r); v.Show != origin.ShowCard || v.Notice.Title != "Background process results" {
		t.Fatalf("got %+v", v)
	}
}

// TestScriptMatches runs origin.js against the same cases.
func TestScriptMatches(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	static := filepath.Join("..", "web", "static")
	out, err := exec.CommandContext(t.Context(), node, filepath.Join("testdata", "run.js"),
		filepath.Join(static, "attach.js"), filepath.Join(static, "notice.js"), filepath.Join(static, "origin.js"), filepath.Join("testdata", "cases.json")).CombinedOutput()
	if err != nil {
		t.Fatalf("origin.js: %v\n%s", err, out)
	}
}

// TestNoMachineKindIsTheUsers is the class guard of "Hermes' text in the user's bubble": every authorship
// kind Hermes stores for a user-role row it wrote (testdata/kinds.json, the KINDS of agent/authorship.py)
// shows as a card or not at all, whatever the row looks like otherwise: bare, with a notice display kind,
// with a typed display kind (a steer marker or skill invocation around machine text), with a submission ID,
// and with text that reads like the user's. A new kind in Hermes needs its line in kinds.json.
func TestNoMachineKindIsTheUsers(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "kinds.json"))
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	if err := json.Unmarshal(raw, &kinds); err != nil || len(kinds) < 20 {
		t.Fatalf("kinds.json: %v (%d kinds)", err, len(kinds))
	}
	texts := []string{
		"[Continuing toward your standing goal]\nGoal: make it fast\n\nContinue working toward this goal.",
		"please fix the build",
		"fix the build\n\n[Continuing toward your standing goal]\nGoal: make it fast\n\nContinue working toward this goal.",
	}
	shapes := []origin.Row{
		{},
		{DisplayKind: "internal_notification"},
		{DisplayKind: "steer"},
		{DisplayKind: "skill_invocation"},
		{SubmissionID: "web-typed-1"},
		{SubmissionID: "hub:7d3c4a52-0000-4000-8000-000000000000"},
	}
	for _, kind := range kinds {
		for _, text := range texts {
			for _, shape := range shapes {
				row := shape
				row.Text = text
				row.Authorship = &origin.Authorship{By: "hermes", Kind: kind}
				if got := origin.Classify(row); got.Show == origin.ShowUser {
					t.Errorf("kind %q, display %q, submission %q, text %.40q: shows as the user's bubble %q", kind, shape.DisplayKind, shape.SubmissionID, text, got.Text)
				}
			}
		}
	}
}
