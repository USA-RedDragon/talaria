package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// companionActions are the companion.act actions the page may send.
func companionActions() []string { return []string{"done", "snooze", "mute", "undo"} }

// companionSettingKeys are the companion.settings keys the page may send.
func companionSettingKeys() []string {
	return []string{"daily_cap", "active_start_hour", "active_end_hour", "quiet_add", "quiet_remove", "interest_remove", "thread_mute",
		fieldEnabled, "digest_time", "min_gap_hours", "sources", "user_name", "github_user", "covered_add", "covered_remove"}
}

const errKey = "error"

// latestNote is the newest note of the Companion, the preview of its line in
// the chat list. The gateway may send it with companion.state; when it does
// not, the hub reads it from the chat's rows.
type latestNote struct {
	NoteID string  `json:"note_id"`
	Text   string  `json:"text"`
	At     float64 `json:"at,omitempty"`
}

// latestCache keeps each user's newest note by the version of the Companion
// chat the page saw (its updated_at), so the chat's rows are read once per
// change and not once per page.
type latestCache struct {
	mu sync.Mutex
	by map[string]latestEntry
}

type latestEntry struct {
	version string
	note    *latestNote
}

func (c *latestCache) get(key, version string) (*latestNote, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.by[key]
	if !ok || version == "" || e.version != version {
		return nil, false
	}
	return e.note, true
}

func (c *latestCache) put(key, version string, n *latestNote) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.by == nil {
		c.by = map[string]latestEntry{}
	}
	c.by[key] = latestEntry{version: version, note: n}
}

// companion is the Companion of the user's backend, or false (with the page
// told there is none) when this hub's service cannot reach one.
func (s *Server) companion(w http.ResponseWriter) (hub.Companion, bool) {
	c, ok := s.svc.(hub.Companion)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{errKey: "this hub has no Companion", "unsupported": true})
	}
	return c, ok
}

// companionAnswer sends what a companion.* method answered, with the backend
// it came from added; a backend with no Companion is a 404 that says so.
func (s *Server) companionAnswer(w http.ResponseWriter, backend string, raw json.RawMessage, err error, extra map[string]any) {
	if errors.Is(err, hub.ErrNoCompanion) {
		writeJSON(w, http.StatusNotFound, map[string]any{errKey: "this agent has no Companion yet", "unsupported": true})
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	out := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			errorJSON(w, http.StatusBadGateway, "the Companion answered something the hub cannot read")
			return
		}
	}
	out["backend"] = backend
	for k, v := range extra {
		out[k] = v
	}
	writeJSON(w, http.StatusOK, out)
}

// handleCompanionState answers companion.state, with the newest note added as
// latest when the gateway did not send it. ?v= is the version of the
// Companion chat the page saw, and ?backend= its backend, when it knows them.
func (s *Server) handleCompanionState(w http.ResponseWriter, r *http.Request) {
	c, ok := s.companion(w)
	if !ok {
		return
	}
	user := userFrom(r)
	backend, raw, err := c.CompanionCall(r.Context(), user, r.URL.Query().Get("backend"), gateway.MethodCompanionState, map[string]any{})
	var extra map[string]any
	if err == nil {
		var probe struct {
			Latest *latestNote `json:"latest"`
		}
		_ = json.Unmarshal(raw, &probe)
		if probe.Latest == nil {
			if n := s.latestNote(r.Context(), user, backend, r.URL.Query().Get("v")); n != nil {
				extra = map[string]any{"latest": n}
			}
		}
	}
	s.companionAnswer(w, backend, raw, err, extra)
}

// latestNote reads the newest note from the Companion chat's rows.
func (s *Server) latestNote(ctx context.Context, user, backend, version string) *latestNote {
	ca, ok := s.svc.(hub.ChatActions)
	if !ok {
		return nil
	}
	key := user + "\x00" + backend
	if n, ok := s.latest.get(key, version); ok {
		return n
	}
	tr, err := ca.Transcript(ctx, user, backend, gateway.CompanionSessionID)
	if err != nil {
		return nil
	}
	var found *latestNote
	for _, m := range slices.Backward(tr.Messages) {
		var row struct {
			Role      string  `json:"role"`
			Text      string  `json:"text"`
			Content   string  `json:"content"`
			Timestamp float64 `json:"timestamp"`
			Meta      any     `json:"display_metadata"`
		}
		if json.Unmarshal(m, &row) != nil || row.Role != "assistant" {
			continue
		}
		id := noteIDOf(row.Meta)
		if id == "" {
			continue
		}
		text := row.Text
		if text == "" {
			text = row.Content
		}
		found = &latestNote{NoteID: id, Text: text, At: row.Timestamp}
		break
	}
	s.latest.put(key, version, found)
	return found
}

// noteIDOf is the companion note_id in a row's display_metadata, an object
// or a JSON string of one.
func noteIDOf(meta any) string {
	if str, ok := meta.(string); ok {
		var m map[string]any
		if json.Unmarshal([]byte(str), &m) != nil {
			return ""
		}
		meta = m
	}
	m, _ := meta.(map[string]any)
	c, _ := m["companion"].(map[string]any)
	id, _ := c["note_id"].(string)
	return id
}

// companionBody reads a JSON object body and the backend it names.
func companionBody(w http.ResponseWriter, r *http.Request) (map[string]any, string, bool) {
	body := map[string]any{}
	if !decode(w, r, &body) {
		return nil, "", false
	}
	backend, _ := body["backend"].(string)
	delete(body, "backend")
	return body, backend, true
}

func (s *Server) handleCompanionAct(w http.ResponseWriter, r *http.Request) {
	c, ok := s.companion(w)
	if !ok {
		return
	}
	body, backend, ok := companionBody(w, r)
	if !ok {
		return
	}
	note, _ := body["note_id"].(string)
	action, _ := body["action"].(string)
	if note == "" || !slices.Contains(companionActions(), action) {
		errorJSON(w, http.StatusBadRequest, "name a note and one of: "+strings.Join(companionActions(), ", "))
		return
	}
	params := map[string]any{"note_id": note, "action": action}
	if until, ok := body["until"].(string); ok && until != "" {
		params["until"] = until
	}
	b, raw, err := c.CompanionCall(r.Context(), userFrom(r), backend, gateway.MethodCompanionAct, params)
	s.companionAnswer(w, b, raw, err, nil)
}

func (s *Server) handleCompanionReply(w http.ResponseWriter, r *http.Request) {
	c, ok := s.companion(w)
	if !ok {
		return
	}
	body, backend, ok := companionBody(w, r)
	if !ok {
		return
	}
	note, _ := body["note_id"].(string)
	if note == "" {
		errorJSON(w, http.StatusBadRequest, "name the note to reply to")
		return
	}
	b, raw, err := c.CompanionCall(r.Context(), userFrom(r), backend, gateway.MethodCompanionReply, map[string]any{"note_id": note})
	s.companionAnswer(w, b, raw, err, nil)
}

func (s *Server) handleCompanionFresh(w http.ResponseWriter, r *http.Request) {
	c, ok := s.companion(w)
	if !ok {
		return
	}
	_, backend, ok := companionBody(w, r)
	if !ok {
		return
	}
	b, raw, err := c.CompanionCall(r.Context(), userFrom(r), backend, gateway.MethodCompanionFresh, map[string]any{})
	s.companionAnswer(w, b, raw, err, nil)
}

func (s *Server) handleCompanionSettings(w http.ResponseWriter, r *http.Request) {
	c, ok := s.companion(w)
	if !ok {
		return
	}
	body, backend, ok := companionBody(w, r)
	if !ok {
		return
	}
	params := map[string]any{}
	for k, v := range body {
		if !slices.Contains(companionSettingKeys(), k) {
			errorJSON(w, http.StatusBadRequest, "unknown setting "+k)
			return
		}
		params[k] = v
	}
	b, raw, err := c.CompanionCall(r.Context(), userFrom(r), backend, gateway.MethodCompanionSettings, params)
	s.companionAnswer(w, b, raw, err, nil)
}
