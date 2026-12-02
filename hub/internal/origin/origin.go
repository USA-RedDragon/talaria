// Package origin decides how a user message of a chat shows: as the user's
// own bubble, as a card for text that Hermes, a plugin, another agent or the
// hub put into the chat, or not at all. Every place that shows user
// messages (the page, the page chat, the Telegram bot, the Markdown export)
// asks Classify, so text the user did not type cannot show as their bubble
// on one surface and as a card on another.
//
// The rule reads the marks Hermes stores on a row first and the text only
// when there are none:
//
//  1. display_kind "hidden" is model scaffolding: not shown.
//  2. display_kind "steer", "skill_invocation" or "content_refused" is what
//     the user typed (Hermes already shows the typed words for these).
//  3. Any other display_kind (internal_notification, process_complete,
//     async_delegation_complete, model_switch, personality_switch,
//     auto_continue, and kinds Hermes adds later) is not typed: a card.
//     A typed message that Hermes put a compaction handoff in front of
//     shows the handoff as a card and the typed words as the bubble.
//  4. A submission ID (display_metadata.submission_id) names who admitted
//     the row: a producer's JSON array (cron, a route wake) or the hub's
//     agent delivery prefix is a card; any other ID is a client send of
//     the user, shown as typed. Its text is never read as a notice, but
//     the notes Hermes added around it for the model are cut (see below).
//  5. Only a row with none of these marks (written before Hermes stored
//     them, imported, or copied without them) is read by its text: the
//     notices in package notice and the exact formats in fallback.go.
//
// Above all of these, Hermes now stores who wrote every user row
// (display_metadata.authorship, agent/authorship.py in Talaria's Hermes):
// by "user" shows the bubble, with typed_text as its text when Hermes kept
// the typed words apart; by "hermes" is a card of its kind (hidden for
// "hidden"). A row with authorship is never read by its text to decide who
// wrote it; only rows written before Hermes stored it fall through to the
// rules above.
//
// View.Text is what the user typed: the notes Hermes put before it (a model
// switch note, a skills reload note) are a card in View.Notice, and the notes
// Hermes and its plugins appended to it for the model are cut, on every
// path. Callers render View.Text as it is and do not cut notes again.
// Attachment lines and the page chat head stay in the text; each surface
// turns them into its own attachments.
//
// A bubble whose text is the expansion of a skill command shows the command
// the user typed, and the expansion is a card after it (skill.go).
//
// internal/web/static/origin.js follows this file; both run against
// testdata/cases.json.
package origin

import (
	"encoding/json"
	"strings"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/notice"
)

// How a row shows.
const (
	// ShowUser is the user's bubble with Text. Notice, when set, is a card
	// shown just before it for text the row also carried.
	ShowUser = "user"
	// ShowCard is a card with Notice only.
	ShowCard = "card"
	// ShowHidden is nothing.
	ShowHidden = "hidden"
)

// AgentInputPrefix starts the submission ID of an agent message the hub
// delivers as a new input (internal/agents InputPrefix).
const AgentInputPrefix = "hermes-hub-agent-"

// Row is what Classify reads of a user message.
type Row struct {
	Text         string `json:"text"`
	DisplayKind  string `json:"display_kind,omitempty"`
	SubmissionID string `json:"submission_id,omitempty"`
	// TypedAsk is display_metadata.typed_ask: the text the user typed on a
	// turn whose content Hermes extended (an image turn).
	TypedAsk string `json:"typed_ask,omitempty"`
	// DisplayText is display_metadata.display_text: the card text Hermes
	// keeps for a notice row.
	DisplayText string `json:"display_text,omitempty"`
	// SkillText is the skill text Hermes keeps beside the typed command of
	// a skill_invocation row, whose Text is only the command.
	SkillText string `json:"skill_text,omitempty"`
	// Authorship is display_metadata.authorship (or a message.start's or a
	// pending input's authorship): who wrote the row. Nil for a row written
	// before Hermes stored it.
	Authorship *Authorship `json:"authorship,omitempty"`
}

// Authorship is who wrote a user row: By "user" or "hermes"; Kind names
// what Hermes wrote; TypedText is the user's own words when the row's text
// holds more than them.
type Authorship struct {
	By        string `json:"by"`
	Kind      string `json:"kind,omitempty"`
	TypedText string `json:"typed_text,omitempty"`
	// HasTyped is true when TypedText was set, even to "".
	HasTyped bool `json:"-"`
}

// UnmarshalJSON keeps whether typed_text was present.
func (a *Authorship) UnmarshalJSON(b []byte) error {
	var m struct {
		By        string  `json:"by"`
		Kind      string  `json:"kind"`
		TypedText *string `json:"typed_text"`
	}
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	*a = Authorship{By: m.By, Kind: m.Kind}
	if m.TypedText != nil {
		a.TypedText, a.HasTyped = *m.TypedText, true
	}
	return nil
}

// Who wrote a row.
const (
	ByUser   = "user"
	ByHermes = "hermes"
)

// kindHidden is a display kind, or an authorship kind, that shows nothing:
// model scaffolding.
const kindHidden = "hidden"

// View is how a row shows.
type View struct {
	Show   string         `json:"show"`
	Text   string         `json:"text,omitempty"`
	Notice *notice.Notice `json:"notice,omitempty"`
	// After holds a card for each block that Hermes joined to the user's
	// message (an agent message, a subagent result, a background process
	// notice): they show after the bubble, never inside it. See Split.
	After []*notice.Notice `json:"after,omitempty"`
	// Why names the rule that decided: "kind", "submission", "text" or
	// "typed".
	Why string `json:"why"`
}

// typedKind reports whether a display kind is one of a row the user typed.
func typedKind(kind string) bool {
	switch kind {
	case "steer", "skill_invocation", "content_refused":
		return true
	}
	return false
}

// Card titles.
const (
	titleModel     = "Model changed"
	titleResumed   = "Picked up after an interrupted turn"
	titleCronInput = "Scheduled job prompt"
	// titleGoal and titleLeftoversGate name the cards of the goal
	// continuation prompt and the end-of-task leftovers notice.
	titleGoal          = "Goal continues"
	titleLeftoversGate = "Files to decide before finishing"
)

// Why values.
const (
	whyKind       = "kind"
	whySubmission = "submission"
	whyText       = "text"
	whyTyped      = "typed"
	whyAuthor     = "authorship"
)

// kindTitle names the card of a display kind Hermes writes for a row it
// adds itself, or "" for a kind with a plain title.
func kindTitle(kind string) string {
	switch kind {
	case "model_switch":
		return titleModel
	case "personality_switch":
		return "Personality changed"
	case "auto_continue":
		return titleResumed
	case "failed_turn":
		return "Turn failed"
	case "tool_result":
		return "Tool result"
	}
	return ""
}

// Classify reads one user message.
func Classify(r Row) View {
	v := classify(r)
	if r.SkillText != "" && strings.TrimSpace(r.DisplayKind) == "skill_invocation" && v.Show == ShowUser {
		if _, n, ok := skillTurn(hub.CutInjectedNotes(r.SkillText)); ok {
			v.After = append([]*notice.Notice{n}, v.After...)
		}
		return v
	}
	return skillFolded(v)
}

// authorTitle names the card of what Hermes wrote, by its authorship kind,
// when the text is no notice package notice reads.
func authorTitle(kind string) string {
	switch kind {
	case "batch_header":
		return "Background process results"
	case "process_notice", "heartbeat":
		return "Background process"
	case "subagent_result":
		return "Subagent result"
	case "subagent_task":
		return "Task from the parent agent"
	case "cron":
		return "Scheduled job result"
	case "compaction":
		return "Earlier conversation summarized"
	case "model_switch":
		return titleModel
	case "personality_switch":
		return "Personality changed"
	case "auto_continue":
		return titleResumed
	case "failed_turn":
		return "Turn failed"
	case "imported":
		return "Imported conversation"
	case "goal":
		return "Goal continues"
	case "leftovers_gate":
		return titleLeftoversGate
	case "leftovers_review":
		return "Files to review"
	case "kanban":
		return "Kanban task"
	}
	return ""
}

// byAuthor is the view of a row that carries its authorship.
func byAuthor(r Row) (View, bool) {
	a := r.Authorship
	if a == nil {
		return View{}, false
	}
	kind := strings.TrimSpace(r.DisplayKind)
	switch a.By {
	case ByUser:
		if kind == kindHidden {
			return View{Show: ShowHidden, Why: whyAuthor}, true
		}
		v := typed(r, whyAuthor)
		if a.HasTyped {
			v.Text = a.TypedText
			if strings.TrimSpace(a.TypedText) == "" && v.Notice != nil {
				return View{Show: ShowCard, Notice: v.Notice, After: v.After, Why: whyAuthor}, true
			}
		}
		return v, true
	case ByHermes:
		if kind == kindHidden || a.Kind == kindHidden {
			return View{Show: ShowHidden, Why: whyAuthor}, true
		}
		if a.Kind == "agent_message" {
			if v, ok := joined(r.Text, whyAuthor); ok && v.Show == ShowCard {
				return v, true
			}
			if inner, ok := UnwrapSteer(r.Text); ok {
				return View{Show: ShowCard, Notice: agentNotice(inner), Why: whyAuthor}, true
			}
			return View{Show: ShowCard, Notice: agentNotice(r.Text), Why: whyAuthor}, true
		}
		if kind != "" && !typedKind(kind) {
			n := kindNotice(kind, r)
			// The same row without its display kind is titled by its authorship kind; a plain
			// notice keeps that title here too.
			if title := authorTitle(a.Kind); title != "" && n.Kind == notice.KindNotice && kindTitle(kind) == "" {
				n.Title = title
			}
			return View{Show: ShowCard, Notice: n, Why: whyAuthor}, true
		}
		text, _ := UnwrapSteer(r.Text)
		// A batch of notices (folded background results) is a card for its
		// lead and the notices' own cards after it.
		if j, ok := joined(text, whyAuthor); ok {
			if j.Show == ShowCard {
				return j, true
			}
			lead := r
			lead.Text, lead.DisplayText = j.Text, ""
			return View{Show: ShowCard, Notice: authorNotice(a.Kind, lead), After: j.After, Why: whyAuthor}, true
		}
		return View{Show: ShowCard, Notice: authorNotice(a.Kind, r), Why: whyAuthor}, true
	}
	return View{}, false
}

// authorNotice is the card of text Hermes wrote: the notice package's card
// when it reads one more specific than a plain notice, else a plain notice
// titled by the kind.
func authorNotice(kind string, r Row) *notice.Notice {
	text, _ := UnwrapSteer(r.Text)
	if n := parse(text); n != nil && (n.Kind != notice.KindNotice || authorTitle(kind) == "") {
		return n
	}
	if n, _, ok := foldedSummary(text); ok {
		return n
	}
	body := r.DisplayText
	if strings.TrimSpace(body) == "" {
		body = text
	}
	title := authorTitle(kind)
	if title == "" {
		title = firstLine(body)
	}
	if title == "" {
		title = "Note from the agent"
	}
	return &notice.Notice{Kind: notice.KindNotice, Title: title, Result: strings.TrimSpace(body)}
}

func classify(r Row) View {
	if v, ok := byAuthor(r); ok {
		return v
	}
	kind := strings.TrimSpace(r.DisplayKind)
	switch {
	case kind == kindHidden:
		return View{Show: ShowHidden, Why: whyKind}
	case typedKind(kind):
		if kind == "steer" {
			if v, ok := steeredAgentRow(r.Text); ok {
				return v
			}
		}
		return typed(r, whyKind)
	case kind != "":
		return View{Show: ShowCard, Notice: kindNotice(kind, r), Why: whyKind}
	}
	if id := strings.TrimSpace(r.SubmissionID); id != "" {
		if strings.HasPrefix(id, AgentInputPrefix) {
			if v, ok := joined(r.Text, whySubmission); ok && v.Show == ShowCard {
				return v
			}
			return View{Show: ShowCard, Notice: agentNotice(r.Text), Why: whySubmission}
		}
		if p := producer(id); p != "" {
			return View{Show: ShowCard, Notice: producerNotice(p, r.Text), Why: whySubmission}
		}
		return typed(r, whySubmission)
	}
	if n := steeredAgent(r.Text); n != nil {
		return View{Show: ShowCard, Notice: n, Why: whyText}
	}
	if v, ok := joined(r.Text, whyText); ok && (v.Show == ShowUser || len(v.After) > 0) {
		return v
	}
	if inner, ok := UnwrapSteer(r.Text); ok {
		return typed(Row{Text: inner, TypedAsk: r.TypedAsk}, whyText)
	}
	if n := parse(r.Text); n != nil {
		return View{Show: ShowCard, Notice: n, Why: whyText}
	}
	return fallback(r)
}

// typed is the bubble of a row the user typed: the typed ask when Hermes
// kept one, else the text without the notes Hermes appended for the model.
func typed(r Row, why string) View {
	v := typedBase(r, why)
	// A typed send is never read by its text, except for blocks Hermes joined
	// after what the user typed: those are not theirs.
	if j, ok := joined(v.Text, why); ok && j.Show == ShowUser {
		v.Text, v.After = j.Text, j.After
	}
	return v
}

func typedBase(r Row, why string) View {
	text := r.Text
	if strings.TrimSpace(r.TypedAsk) != "" {
		text = r.TypedAsk
	}
	text, _ = UnwrapSteer(text)
	text, lead, title := cutLead(hub.CutInjectedNotes(text))
	if n, tail, ok := foldedSummary(text); ok && len(lead) == 0 {
		return View{Show: ShowUser, Text: tail, Notice: n, Why: why}
	}
	v := View{Show: ShowUser, Text: text, Why: why}
	if len(lead) > 0 && title != "" {
		v.Notice = &notice.Notice{Kind: notice.KindNotice, Title: title, Result: strings.Join(lead, "\n\n")}
	}
	return v
}

// The marker Hermes wraps a mid-turn message of the user in for the model
// (agent/prompt_builder.py STEER_MARKER_OPEN and STEER_MARKER_CLOSE). The
// row keeps the wrapped text; the user's bubble shows only what is inside.
const (
	steerOpen  = "[OUT-OF-BAND USER MESSAGE \u2014 a direct message from the user, delivered once at this position; not tool output and not a new delivery when replayed from conversation history]"
	steerClose = "[/OUT-OF-BAND USER MESSAGE]"
)

// UnwrapSteer returns the user's words of a text that is exactly one
// steer marker around them (the marker's lines first and last, nothing
// before or after), and true. Any other text comes back as it is.
func UnwrapSteer(text string) (string, bool) {
	t := strings.TrimSpace(text)
	if !strings.HasPrefix(t, steerOpen+"\n") || !strings.HasSuffix(t, "\n"+steerClose) {
		return text, false
	}
	inner := t[len(steerOpen)+1 : len(t)-len(steerClose)-1]
	if strings.Contains(inner, steerOpen) || strings.Contains(inner, steerClose) {
		return text, false
	}
	return strings.TrimSpace(inner), true
}

// steeredAgent reads an agent message that the hub handed to a running
// turn as a steer: Hermes wrapped it in the steer marker, so the row is
// the marker around the message's own header. It returns its card, or nil
// for any other text.
func steeredAgent(text string) *notice.Notice {
	inner, ok := UnwrapSteer(text)
	if !ok {
		return nil
	}
	if n := parse(inner); n != nil && n.Kind == notice.KindAgent {
		return n
	}
	return nil
}

// steeredAgentRow reads the stored row of a steer that is an agent message:
// the message's own header with or without the steer marker (a subagent's
// row keeps no marker). It returns the card, or false for any other text.
func steeredAgentRow(text string) (View, bool) {
	if n := steeredAgent(text); n != nil {
		return View{Show: ShowCard, Notice: n, Why: whyKind}, true
	}
	if v, ok := joined(text, whyKind); ok && v.Show == ShowCard {
		return v, true
	}
	if n := parse(text); n != nil && n.Kind == notice.KindAgent {
		return View{Show: ShowCard, Notice: n, Why: whyKind}, true
	}
	return View{}, false
}

// foldedSummary reads a typed message that Hermes put a compaction handoff
// in front of, when the compacted chat's next user message came first in
// what it kept: the summary is a card, and what follows its end line is
// what the user typed.
func foldedSummary(text string) (*notice.Notice, string, bool) {
	t := strings.TrimSpace(text)
	i := strings.LastIndex(t, hub.CompactionEnd)
	if i < 0 {
		return nil, "", false
	}
	tail := strings.TrimSpace(t[i+len(hub.CompactionEnd):])
	summary, count, ok := hub.CompactionSummary(t[:i])
	if !ok || tail == "" {
		return nil, "", false
	}
	return notice.Compaction(summary, count), tail, true
}

func kindNotice(kind string, r Row) *notice.Notice {
	text := r.DisplayText
	if strings.TrimSpace(text) == "" {
		text = r.Text
	}
	if n := parse(r.Text); n != nil {
		return n
	}
	if n := parse(text); n != nil {
		return n
	}
	title := kindTitle(kind)
	if title == "" {
		title = firstLine(text)
	}
	if title == "" {
		title = "Note from the agent"
	}
	return &notice.Notice{Kind: notice.KindNotice, Title: title, Result: strings.TrimSpace(text)}
}

func agentNotice(text string) *notice.Notice {
	if n := parse(text); n != nil && n.Kind == notice.KindAgent {
		return n
	}
	return &notice.Notice{Kind: notice.KindAgent, Title: "Message from another agent", Result: strings.TrimSpace(text)}
}

// producer is the producer that a JSON array submission ID names, as in
// gateway.Producer.
func producer(id string) string {
	if !strings.HasPrefix(id, "[") {
		return ""
	}
	var parts []any
	if json.Unmarshal([]byte(id), &parts) != nil || len(parts) == 0 {
		return ""
	}
	p, _ := parts[0].(string)
	if p == "" {
		return "hermes"
	}
	return p
}

func producerNotice(p, text string) *notice.Notice {
	if n := parse(text); n != nil {
		return n
	}
	title := "Result from " + p
	if p == "cron" {
		title = "Scheduled job result"
	}
	return &notice.Notice{Kind: notice.KindNotice, Title: title, Result: strings.TrimSpace(text)}
}

func unbracket(l string) string {
	if strings.HasPrefix(l, "[") {
		if i := strings.Index(l, "] "); i > 1 {
			return l[1:i]
		}
	}
	return strings.TrimSuffix(strings.TrimPrefix(l, "["), "]")
}

func firstLine(s string) string {
	for l := range strings.SplitSeq(s, "\n") {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		l = unbracket(l)
		r := []rune(l)
		if len(r) > 120 {
			return strings.TrimSpace(string(r[:120])) + "…"
		}
		return l
	}
	return ""
}

// FromJSON reads a row of session.resume or session.transcript: text or
// content, display_kind, and display_metadata's submission_id, typed_ask
// and display_text (a transcript row may also carry submission_id at its
// top level).
func FromJSON(raw json.RawMessage) Row {
	var m struct {
		Text         *string         `json:"text"`
		Content      json.RawMessage `json:"content"`
		DisplayKind  string          `json:"display_kind"`
		SubmissionID string          `json:"submission_id"`
		SkillText    string          `json:"skill_text"`
		Meta         json.RawMessage `json:"display_metadata"`
		Authorship   *Authorship     `json:"authorship"`
	}
	if json.Unmarshal(raw, &m) != nil {
		return Row{}
	}
	r := Row{DisplayKind: m.DisplayKind, SubmissionID: m.SubmissionID, SkillText: m.SkillText, Authorship: m.Authorship}
	if m.Text != nil {
		r.Text = *m.Text
	} else {
		r.Text = contentText(m.Content)
	}
	meta := Meta(m.Meta)
	if r.SubmissionID == "" {
		r.SubmissionID = meta.SubmissionID
	}
	r.TypedAsk, r.DisplayText = meta.TypedAsk, meta.DisplayText
	if meta.Authorship != nil {
		r.Authorship = meta.Authorship
	}
	return r
}

// Metadata is the part of display_metadata Classify reads.
type Metadata struct {
	SubmissionID string `json:"submission_id"`
	TypedAsk     string `json:"typed_ask"`
	DisplayText  string `json:"display_text"`
	// Authorship is who wrote the row, nil when Hermes stored none.
	Authorship *Authorship `json:"authorship"`
}

// Meta reads display_metadata, an object or a JSON string of one.
func Meta(raw json.RawMessage) Metadata {
	var out Metadata
	if len(raw) == 0 {
		return out
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		raw = json.RawMessage(s)
	}
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return out
	}
	if a, ok := m["authorship"]; ok {
		if b, err := json.Marshal(a); err == nil {
			var au Authorship
			if json.Unmarshal(b, &au) == nil && (au.By == ByUser || au.By == ByHermes) {
				out.Authorship = &au
			}
		}
	}
	out.SubmissionID, _ = m["submission_id"].(string)
	out.TypedAsk, _ = m["typed_ask"].(string)
	out.DisplayText, _ = m["display_text"].(string)
	return out
}

func contentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var texts []string
	for _, p := range parts {
		if p.Type == "text" || p.Type == "input_text" {
			texts = append(texts, p.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// parse reads a notice without the notes Hermes appends to a message for
// the model (hub.CutInjectedNotes).
func parse(text string) *notice.Notice {
	return notice.Parse(hub.CutInjectedNotes(text))
}
