package gatewaytest

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
)

// Companion is the state the fake keeps for the user's Companion, as the
// companion.* methods of the Hermes fork read and change it. The notes
// themselves are assistant rows of the session CompanionSessionID whose
// display_metadata.companion names each one; a note with no entry in Notes
// is open.
type Companion struct {
	Notes     map[string]gateway.CompanionNote
	Threads   []gateway.CompanionThread
	Interests []string
	Quiet     []string
	Settings  gateway.CompanionSettings
	// RejectKeys are companion.settings keys this Hermes refuses with the 4000 a params model with
	// extra="forbid" answers, as Hermes t86 does for the keys it reads but cannot write.
	RejectKeys []string
	SentToday  int
	Watching   int
}

type companionData struct {
	Companion
	// chats are the chats replies forked, by note id.
	chats map[string]string
}

// NoCompanionSupport makes every companion.* method an unknown method, as on
// a Hermes from before the Companion.
func (g *Gateway) NoCompanionSupport() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.noCompanion = true
}

// SetCompanion sets the Companion's state.
func (g *Gateway) SetCompanion(c Companion) {
	g.mu.Lock()
	defer g.mu.Unlock()
	c.Notes = maps.Clone(c.Notes)
	if c.Notes == nil {
		c.Notes = map[string]gateway.CompanionNote{}
	}
	g.companion = &companionData{Companion: c, chats: map[string]string{}}
}

// CompanionSettings is the settings as the page last changed them.
func (g *Gateway) CompanionSettings() gateway.CompanionSettings {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.companion == nil {
		return gateway.CompanionSettings{}
	}
	return g.companion.Settings
}

func (g *Gateway) companionData() *companionData {
	if g.companion == nil {
		g.companion = &companionData{Companion: Companion{Notes: map[string]gateway.CompanionNote{}}, chats: map[string]string{}}
	}
	return g.companion
}

// companionRows are the notes of the Companion session: id to row.
func (g *Gateway) companionRows() (ids []string, rows map[string]map[string]any) {
	rows = map[string]map[string]any{}
	s := g.sessions[gateway.CompanionSessionID]
	if s == nil {
		return nil, rows
	}
	for _, m := range s.Messages {
		md, _ := m[kDisplayMeta].(map[string]any)
		c, _ := md["companion"].(map[string]any)
		if id, _ := c["note_id"].(string); id != "" {
			ids = append(ids, id)
			rows[id] = m
		}
	}
	return ids, rows
}

func (g *Gateway) companionState() map[string]any {
	d := g.companionData()
	ids, _ := g.companionRows()
	notes := map[string]gateway.CompanionNote{}
	for _, id := range ids {
		n, ok := d.Notes[id]
		if !ok {
			n = gateway.CompanionNote{State: "open"}
		}
		if chat, ok := d.chats[id]; ok {
			title := g.sessions[chat].Title
			n.ChatID, n.ChatTitle = &chat, &title
		}
		notes[id] = n
	}
	threads := d.Threads
	if threads == nil {
		threads = []gateway.CompanionThread{}
	}
	return map[string]any{"notes": notes, "threads": threads, "interests": nonNil(d.Interests), "quiet": nonNil(d.Quiet),
		"settings": d.Settings, "sent_today": d.SentToday, "watching": d.Watching}
}

// noteState is one note's state as companion.state shows it.
func (g *Gateway) noteState(id string) gateway.CompanionNote {
	n, _ := g.companionState()["notes"].(map[string]gateway.CompanionNote)
	return n[id]
}

func nonNil(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

func (g *Gateway) companionOff(method string) (string, bool) {
	// A fake with no Companion set up is an agent from before it.
	if g.noCompanion || g.companion == nil {
		return "unknown method: " + method, true
	}
	return "", false
}

func (g *Gateway) hCompanionState(_ *conn, _ map[string]any) (any, string, func()) {
	if r, off := g.companionOff(gateway.MethodCompanionState); off {
		return nil, r, nil
	}
	return g.companionState(), "", nil
}

const stDone = "done"

func stateText(state, until string) string {
	switch state {
	case stDone:
		return "Done. It won't come back."
	case "muted":
		return "Muted this topic. It won't come back."
	case "snoozed":
		return "Snoozed until " + until + "."
	}
	return ""
}

func (g *Gateway) hCompanionAct(_ *conn, p map[string]any) (any, string, func()) {
	if r, off := g.companionOff(gateway.MethodCompanionAct); off {
		return nil, r, nil
	}
	d := g.companionData()
	id, action := str(p, "note_id"), str(p, "action")
	if _, rows := g.companionRows(); rows[id] == nil || !slices.Contains([]string{stDone, "snooze", "mute", "undo"}, action) {
		return nil, errInvalidParams, nil
	}
	n := d.Notes[id]
	switch action {
	case stDone:
		n.State, n.StateText = stDone, stateText(stDone, "")
	case "snooze":
		n.State, n.StateText = "snoozed", stateText("snoozed", str(p, "until"))
	case "mute":
		n.State, n.StateText = "muted", stateText("muted", "")
	case "undo":
		n.State, n.StateText = "open", ""
	}
	d.Notes[id] = n
	return g.noteState(id), "", nil
}

func (g *Gateway) hCompanionReply(_ *conn, p map[string]any) (any, string, func()) {
	if r, off := g.companionOff(gateway.MethodCompanionReply); off {
		return nil, r, nil
	}
	d := g.companionData()
	id := str(p, "note_id")
	_, rows := g.companionRows()
	row := rows[id]
	if row == nil {
		return nil, gateway.ReasonNotFound, nil
	}
	if chat, ok := d.chats[id]; ok {
		return gateway.CompanionChat{SessionID: chat, Title: g.sessions[chat].Title, Created: false}, "", nil
	}
	text, _ := row[kText].(string)
	title := strings.TrimSpace(text)
	if r := []rune(title); len(r) > 40 {
		title = string(r[:40])
	}
	first := maps.Clone(row)
	meta, _ := first[kDisplayMeta].(map[string]any)
	md := maps.Clone(meta)
	md["origin_session"] = gateway.CompanionSessionID
	first[kDisplayMeta] = md
	s := &Session{ID: "local-" + randHex()[:16], Title: title, Live: true, StartedAt: float64(time.Now().Unix()), epoch: randHex(),
		prompts: map[string]gateway.Prompt{}, subs: map[*conn]string{}, Model: kSmall, Provider: kLocal, Messages: []map[string]any{first}}
	g.sessions[s.ID] = s
	d.chats[id] = s.ID
	return gateway.CompanionChat{SessionID: s.ID, Title: s.Title, Created: true}, "", nil
}

func (g *Gateway) hCompanionFresh(_ *conn, _ map[string]any) (any, string, func()) {
	if r, off := g.companionOff(gateway.MethodCompanionFresh); off {
		return nil, r, nil
	}
	s := &Session{ID: "local-" + randHex()[:16], Title: "Companion chat", Live: true, StartedAt: float64(time.Now().Unix()), epoch: randHex(),
		prompts: map[string]gateway.Prompt{}, subs: map[*conn]string{}, Model: kSmall, Provider: kLocal}
	g.sessions[s.ID] = s
	return gateway.CompanionChat{SessionID: s.ID, Title: s.Title, Created: true}, "", nil
}

func (g *Gateway) hCompanionSettings(_ *conn, p map[string]any) (any, string, func()) {
	if r, off := g.companionOff(gateway.MethodCompanionSettings); off {
		return nil, r, nil
	}
	d := g.companionData()
	for _, k := range keys(p) {
		if slices.Contains(d.RejectKeys, k) {
			return nil, "invalid params for companion.settings: " + k + ": Extra inputs are not permitted — the client and the Hermes backend are out of sync (different versions); run `hermes update` and restart both", nil
		}
	}
	if n, ok := num(p, "daily_cap"); ok {
		d.Settings.DailyCap = int(n)
	}
	if n, ok := num(p, "active_start_hour"); ok {
		d.Settings.ActiveStartHour = int(n)
	}
	if n, ok := num(p, "active_end_hour"); ok {
		d.Settings.ActiveEndHour = int(n)
	}
	if n, ok := num(p, "min_gap_hours"); ok {
		d.Settings.MinGapHours = int(n)
	}
	if on, ok := p["enabled"].(bool); ok {
		d.Settings.Enabled = &on
	}
	for key, dst := range map[string]*string{"digest_time": &d.Settings.DigestTime, "user_name": &d.Settings.UserName, "github_user": &d.Settings.GithubUser} {
		if v, ok := p[key].(string); ok {
			*dst = v
		}
	}
	if src, ok := p["sources"].(map[string]any); ok {
		d.Settings.Sources = maps.Clone(d.Settings.Sources)
		if d.Settings.Sources == nil {
			d.Settings.Sources = map[string]bool{}
		}
		for k, v := range src {
			d.Settings.Sources[k], _ = v.(bool)
		}
	}
	if v := str(p, "covered_add"); v != "" && !slices.Contains(d.Settings.Covered, v) {
		d.Settings.Covered = append(slices.Clone(d.Settings.Covered), v)
	}
	if v := str(p, "covered_remove"); v != "" {
		d.Settings.Covered = slices.DeleteFunc(slices.Clone(d.Settings.Covered), func(x string) bool { return x == v })
	}
	if v := str(p, "quiet_add"); v != "" && !slices.Contains(d.Quiet, v) {
		d.Quiet = append(slices.Clone(d.Quiet), v)
	}
	if v := str(p, "quiet_remove"); v != "" {
		d.Quiet = slices.DeleteFunc(slices.Clone(d.Quiet), func(x string) bool { return x == v })
	}
	if v := str(p, "interest_remove"); v != "" {
		d.Interests = slices.DeleteFunc(slices.Clone(d.Interests), func(x string) bool { return x == v })
	}
	if tm, ok := p["thread_mute"].(map[string]any); ok {
		muted, _ := tm["muted"].(bool)
		d.Threads = slices.Clone(d.Threads)
		for i := range d.Threads {
			if d.Threads[i].ID == str(tm, "id") {
				d.Threads[i].Muted = muted
			}
		}
	}
	return g.companionState(), "", nil
}
