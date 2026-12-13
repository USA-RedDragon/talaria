package web_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

const (
	cmpNote    = "note_id"
	cmpZone    = "America/Chicago"
	cmpID      = "companion"
	cmpNoteOne = "n-pi"
	cmpNoteTwo = "n-lease"
	cmpTextPi  = "Your Raspberry Pi order left the depot on Dec 3. It arrives Tuesday."
	cmpTextLse = "The lease renewal is due Dec 15 and Dana hasn't had a reply yet."
)

// companionRow is one note: an assistant row of the companion session whose
// display_metadata.companion names the note and why it was sent.
func companionRow(id, text, chat string) map[string]any {
	return map[string]any{kRole: roleAssistant, kText: text, kTimestamp: float64(1700000000),
		keyDisplayMeta: map[string]any{cmpID: map[string]any{cmpNote: id, "items": []any{},
			"why": map[string]any{"reason": "you asked about it", keySession: "pi-cluster", "title": chat, "date": "Nov 28"}}}}
}

// companionFixture is the Companion session with two notes, and the state
// the gateway keeps for them.
func companionFixture(e *hubEnv) {
	e.gw.AddSession(&gatewaytest.Session{ID: cmpID, Title: titleCompanion, Live: true, StartedAt: float64(time.Now().Add(time.Hour).Unix()),
		Messages: []map[string]any{companionRow(cmpNoteOne, cmpTextPi, "pi-cluster"), companionRow(cmpNoteTwo, cmpTextLse, "apartment-lease")}})
	e.gw.SetCompanion(companionFull())
}

// newCompanionKeys are the companion.settings keys Settings, Companion saves.
func newCompanionKeys() []string {
	return []string{keyEnabled, "digest_time", "min_gap_hours", "sources", "user_name", "github_user", "covered_add", "covered_remove"}
}

// variantRefused is the Hermes that refuses some writes after showing the tab.
const variantRefused = "refused"

// companionFull is a Hermes that reads and writes every Companion setting.
func companionFull() gatewaytest.Companion {
	return gatewaytest.Companion{
		Threads:   []gateway.CompanionThread{{ID: "t1", Title: "Pi order arrives Tue", Sub: "from pi-cluster · Nov 28"}},
		Interests: []string{"Re:Zero light novels", "Home cluster upkeep"},
		Quiet:     []string{"Sports scores"},
		Settings: gateway.CompanionSettings{DailyCap: 3, ActiveStartHour: 8, ActiveEndHour: 21, Timezone: cmpZone,
			MinGapHours: 2, Enabled: cmpEnabled(), DigestTime: "08:00", UserName: nameAlice, GithubUser: userAlice, Covered: []string{topicWeather},
			Sources:  map[string]bool{"loops": true, "github": true, "hn": true, "arxiv": true, "local_news": true, "homelab": false, "wire": false},
			Writable: append([]string{"daily_cap", "active_start_hour", "active_end_hour"}, newCompanionKeys()...)},
		SentToday: 2, Watching: 1,
	}
}

// A refused save reads plainly: no gateway jargon, and no command the reader cannot run.
func TestCompanionRefusedSettingsReadPlainly(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.gw.AddSession(&gatewaytest.Session{ID: cmpID, Title: titleCompanion, Live: true, StartedAt: 800})
	c := companionFull()
	c.RejectKeys = []string{"enabled"}
	e.gw.SetCompanion(c)
	cl := client(t)
	m := login(t, e, cl)
	var out map[string]any
	if s := companionCall(t, e, cl, m, http.MethodPost, "/api/companion/settings", map[string]any{"enabled": false}, &out); s != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", s)
	}
	msg, _ := out["error"].(string)
	for _, bad := range []string{"hermes update", "gateway error", "out of sync", "Extra inputs", "4000"} {
		if strings.Contains(msg, bad) {
			t.Fatalf("the refusal shows %q: %s", bad, msg)
		}
	}
	if !strings.Contains(msg, "doesn't support this setting yet") {
		t.Fatalf("the refusal = %q", msg)
	}
}

func companionCall(t *testing.T, e *hubEnv, c *http.Client, m me, method, path string, body any, out any) int {
	t.Helper()
	return apiJSON(t, c, method, e.url+path, m.CSRF, body, out)
}

type cmpState struct {
	Backend string `json:"backend"`
	Notes   map[string]struct {
		State     string  `json:"state"`
		StateText string  `json:"state_text"`
		ChatID    *string `json:"chat_id"`
		ChatTitle *string `json:"chat_title"`
	} `json:"notes"`
	Threads   []gateway.CompanionThread `json:"threads"`
	Interests []string                  `json:"interests"`
	Quiet     []string                  `json:"quiet"`
	Settings  gateway.CompanionSettings `json:"settings"`
	SentToday int                       `json:"sent_today"`
	Watching  int                       `json:"watching"`
	Latest    *struct {
		NoteID string `json:"note_id"`
		Text   string `json:"text"`
	} `json:"latest"`
}

func TestCompanionStateAndSettings(t *testing.T) {
	t.Parallel()
	e := setup(t)
	companionFixture(e)
	c := client(t)
	m := login(t, e, c)
	var st cmpState
	if code := companionCall(t, e, c, m, http.MethodGet, "/api/companion/state", nil, &st); code != http.StatusOK {
		t.Fatalf("state = %d", code)
	}
	if st.Backend == "" || st.SentToday != 2 || st.Watching != 1 || len(st.Threads) != 1 || st.Settings.DailyCap != 3 || len(st.Interests) != 2 {
		t.Fatalf("state = %+v", st)
	}
	// The newest note is the line's preview: the hub reads it from the session.
	if st.Latest == nil || st.Latest.NoteID != cmpNoteTwo || st.Latest.Text != cmpTextLse {
		t.Fatalf("latest = %+v", st.Latest)
	}
	var after cmpState
	body := map[string]any{"daily_cap": 5, "quiet_add": "Weather", "interest_remove": "Home cluster upkeep", "thread_mute": map[string]any{"id": "t1", "muted": true}}
	if code := companionCall(t, e, c, m, http.MethodPost, "/api/companion/settings", body, &after); code != http.StatusOK {
		t.Fatalf("settings = %d", code)
	}
	if after.Settings.DailyCap != 5 || !strings.Contains(strings.Join(after.Quiet, ","), "Weather") || len(after.Interests) != 1 || !after.Threads[0].Muted {
		t.Fatalf("after settings = %+v", after)
	}
}

func TestCompanionSettingsCarryTheSwitchSourcesAndAboutYou(t *testing.T) {
	t.Parallel()
	e := setup(t)
	companionFixture(e)
	c := client(t)
	m := login(t, e, c)
	var after cmpState
	body := map[string]any{keyEnabled: false, "digest_time": timeDigest, "min_gap_hours": 3, "user_name": nameAlice,
		"github_user": userAlice, "covered_add": topicWeather, "sources": map[string]any{"hn": false}}
	if code := companionCall(t, e, c, m, http.MethodPost, "/api/companion/settings", body, &after); code != http.StatusOK {
		t.Fatalf("settings = %d", code)
	}
	s := after.Settings
	if s.Enabled == nil || *s.Enabled || s.DigestTime != timeDigest || s.MinGapHours != 3 || s.UserName != nameAlice ||
		s.GithubUser != userAlice || len(s.Covered) != 1 || s.Sources["hn"] {
		t.Fatalf("after = %+v", s)
	}
	if code := companionCall(t, e, c, m, http.MethodPost, "/api/companion/settings", map[string]any{textNope: 1}, &after); code != http.StatusBadRequest {
		t.Fatalf("unknown key = %d", code)
	}
}

func TestCompanionActUndoAndReply(t *testing.T) {
	t.Parallel()
	e := setup(t)
	companionFixture(e)
	c := client(t)
	m := login(t, e, c)
	var note struct {
		State     string `json:"state"`
		StateText string `json:"state_text"`
	}
	if code := companionCall(t, e, c, m, http.MethodPost, "/api/companion/act", map[string]any{cmpNote: cmpNoteOne, fieldAction: qDone}, &note); code != http.StatusOK || note.State != qDone {
		t.Fatalf("done = %d %+v", code, note)
	}
	if code := companionCall(t, e, c, m, http.MethodPost, "/api/companion/act", map[string]any{cmpNote: cmpNoteOne, fieldAction: "snooze", "until": "friday"}, &note); code != http.StatusOK || note.State != "snoozed" {
		t.Fatalf("snooze = %d %+v", code, note)
	}
	if code := companionCall(t, e, c, m, http.MethodPost, "/api/companion/act", map[string]any{cmpNote: cmpNoteOne, fieldAction: "undo"}, &note); code != http.StatusOK || note.State != "open" {
		t.Fatalf("undo = %d %+v", code, note)
	}
	var bad map[string]any
	if code := companionCall(t, e, c, m, http.MethodPost, "/api/companion/act", map[string]any{cmpNote: cmpNoteOne, fieldAction: "explode"}, &bad); code != http.StatusBadRequest {
		t.Fatalf("bad action = %d", code)
	}
	if code := companionCall(t, e, c, m, http.MethodPost, "/api/companion/act", map[string]any{fieldAction: qDone}, &bad); code != http.StatusBadRequest {
		t.Fatalf("no note = %d", code)
	}
	var r1, r2 struct {
		Backend   string `json:"backend"`
		SessionID string `json:"session_id"`
		Title     string `json:"title"`
		Created   bool   `json:"created"`
	}
	if code := companionCall(t, e, c, m, http.MethodPost, "/api/companion/reply", map[string]any{cmpNote: cmpNoteOne}, &r1); code != http.StatusOK || !r1.Created || r1.SessionID == "" || r1.Backend == "" {
		t.Fatalf("reply = %d %+v", code, r1)
	}
	if code := companionCall(t, e, c, m, http.MethodPost, "/api/companion/reply", map[string]any{cmpNote: cmpNoteOne}, &r2); code != http.StatusOK || r2.Created || r2.SessionID != r1.SessionID {
		t.Fatalf("second reply = %d %+v (first %+v)", code, r2, r1)
	}
	// The forked chat's first row is the note, with its metadata and origin.
	s, ok := e.gw.Session(r1.SessionID)
	if !ok || len(s.Messages) == 0 {
		t.Fatalf("forked session = %+v", s)
	}
	first, err := json.Marshal(s.Messages[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(first), cmpNoteOne) || !strings.Contains(string(first), `"origin_session":"companion"`) {
		t.Fatalf("first row = %s", first)
	}
	var st cmpState
	companionCall(t, e, c, m, http.MethodGet, "/api/companion/state", nil, &st)
	if got := st.Notes[cmpNoteOne]; got.ChatID == nil || *got.ChatID != r1.SessionID {
		t.Fatalf("note state after reply = %+v", got)
	}
	var fresh struct {
		Backend   string `json:"backend"`
		SessionID string `json:"session_id"`
	}
	if code := companionCall(t, e, c, m, http.MethodPost, "/api/companion/fresh", map[string]any{}, &fresh); code != http.StatusOK || fresh.SessionID == "" || fresh.SessionID == r1.SessionID {
		t.Fatalf("fresh = %d %+v", code, fresh)
	}
}

// A hub rolled before the Companion fork gets method-not-found: the hub
// answers 404 with unsupported, which the page takes as "no Companion line".
func TestCompanionUnsupported(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.gw.NoCompanionSupport()
	c := client(t)
	m := login(t, e, c)
	var out map[string]any
	if code := companionCall(t, e, c, m, http.MethodGet, "/api/companion/state", nil, &out); code != http.StatusNotFound {
		t.Fatalf("state = %d %v", code, out)
	}
	if code := companionCall(t, e, c, m, http.MethodPost, "/api/companion/fresh", map[string]any{}, &out); code != http.StatusNotFound {
		t.Fatalf("fresh = %d", code)
	}
	if out["unsupported"] != true {
		t.Fatalf("body = %v", out)
	}
}

func TestCompanionNeedsSignIn(t *testing.T) {
	t.Parallel()
	e := setup(t)
	c := client(t)
	if resp, _ := get(t, c, e.url+"/api/companion/state"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous state = %d", resp.StatusCode)
	}
	m := login(t, e, c)
	if resp, _ := post(t, c, e.url+"/api/companion/fresh", "", "", map[string]any{}); resp.StatusCode == http.StatusOK {
		t.Fatalf("fresh without a CSRF token = %d (token %q)", resp.StatusCode, m.CSRF)
	}
}

func cmpEnabled() *bool { on := true; return &on }
