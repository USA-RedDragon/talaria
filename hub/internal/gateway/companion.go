package gateway

import "slices"

// The Companion's methods. The Companion is one chat per user (session id
// CompanionSessionID) whose assistant rows are notes; the live state of each
// note comes from companion.state, since rows are immutable. A gateway from
// before the Companion answers each of these with method-not-found.
const (
	MethodCompanionState    = "companion.state"
	MethodCompanionAct      = "companion.act"
	MethodCompanionReply    = "companion.reply"
	MethodCompanionFresh    = "companion.fresh"
	MethodCompanionSettings = "companion.settings"
)

// CompanionSessionID is the Companion chat's session id.
const CompanionSessionID = "companion"

// CompanionThread is an open thread the Companion watches.
type CompanionThread struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	Sub   string `json:"sub"`
	Muted bool   `json:"muted"`
}

// CompanionSettings is how often and when the Companion speaks.
type CompanionSettings struct {
	DailyCap        int    `json:"daily_cap"`
	ActiveStartHour int    `json:"active_start_hour"`
	ActiveEndHour   int    `json:"active_end_hour"`
	Timezone        string `json:"timezone"`
	// The rest is what Settings, Companion edits; a gateway from before it sends none of them.
	MinGapHours int             `json:"min_gap_hours,omitempty"`
	Enabled     *bool           `json:"enabled,omitempty"`
	DigestTime  string          `json:"digest_time,omitempty"`
	UserName    string          `json:"user_name,omitempty"`
	GithubUser  string          `json:"github_user,omitempty"`
	Covered     []string        `json:"covered_topics,omitempty"`
	Sources     map[string]bool `json:"sources,omitempty"`
	// Writable lists the companion.settings keys this Hermes accepts. The page shows the settings
	// it can save, so a Hermes that reads the new fields but cannot write them keeps the old panel.
	Writable []string `json:"writable,omitempty"`
}

// WritesSettings reports whether companion.settings accepts everything Settings, Companion saves.
func (s CompanionSettings) WritesSettings() bool {
	for _, k := range []string{"enabled", "digest_time", "min_gap_hours", "sources", "user_name", "github_user", "covered_add", "covered_remove"} {
		if !slices.Contains(s.Writable, k) {
			return false
		}
	}
	return true
}

// CompanionNote is one note's live state: open, done, snoozed or muted, with
// the words for it and the chat a reply forked, when one did.
type CompanionNote struct {
	State     string  `json:"state"`
	StateText string  `json:"state_text"`
	ChatID    *string `json:"chat_id"`
	ChatTitle *string `json:"chat_title"`
}

// CompanionState is companion.state's result.
type CompanionState struct {
	Notes     map[string]CompanionNote `json:"notes"`
	Threads   []CompanionThread        `json:"threads"`
	Interests []string                 `json:"interests"`
	Quiet     []string                 `json:"quiet"`
	Settings  CompanionSettings        `json:"settings"`
	SentToday int                      `json:"sent_today"`
	Watching  int                      `json:"watching"`
}

// CompanionChat is companion.reply's and companion.fresh's result. Created is
// false when a reply reopened the chat an earlier reply made.
type CompanionChat struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	Created   bool   `json:"created"`
}
