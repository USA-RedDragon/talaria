package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// maxDraft bounds a draft's text.
const maxDraft = 64 << 10

func (s *Server) composeRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/sessions/{backend}/{session}/draft", s.api(s.handleDraft))
	mux.Handle("PUT /api/sessions/{backend}/{session}/draft", s.api(s.handleSetDraft))
	mux.Handle("POST /api/sessions/{backend}/{session}/pin", s.api(s.handlePin))
	mux.Handle("PUT /api/pins/order", s.api(s.handlePinOrder))
	mux.Handle("POST /api/sessions/{backend}/{session}/read", s.api(s.handleRead))
	mux.Handle("GET /api/sessions/{backend}/{session}/commands", s.api(s.handleCommands))
	mux.Handle("GET /api/sessions/{backend}/{session}/transcript", s.api(s.handleTranscript))
	mux.Handle("GET /api/sessions/{backend}/{session}/earlier", s.api(s.handleEarlier))
	mux.Handle("POST /api/sessions/{backend}/{session}/rewind", s.api(s.handleRewind))
	mux.Handle("POST /api/sessions/{backend}/{session}/branch", s.api(s.handleBranch))
}

// allowedHere fails the request unless the user may use the path's
// backend.
func (s *Server) allowedHere(w http.ResponseWriter, r *http.Request) bool {
	a, ok := s.svc.(interface {
		Allowed(ctx context.Context, user, backendID string) error
	})
	if !ok {
		return true
	}
	if err := a.Allowed(r.Context(), userFrom(r), r.PathValue("backend")); err != nil {
		s.fail(w, err)
		return false
	}
	return true
}

// chatStore returns the chat store after the access check, or answers 404
// when the hub keeps no chat state.
func (s *Server) chatStore(w http.ResponseWriter, r *http.Request) (hub.ChatStore, bool) {
	cs, ok := s.userChats(w)
	if !ok || !s.allowedHere(w, r) {
		return nil, false
	}
	return cs, true
}

// userChats is the chat store, or answers 404 when the hub keeps none. It
// only reads and writes the signed-in user's own marks.
func (s *Server) userChats(w http.ResponseWriter) (hub.ChatStore, bool) {
	if s.chats == nil {
		errorJSON(w, http.StatusNotFound, "the hub keeps no drafts or chat marks")
		return nil, false
	}
	return s.chats, true
}

type draftJSON struct {
	Text      string    `json:"text"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

func (s *Server) handleDraft(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.chatStore(w, r)
	if !ok {
		return
	}
	text, at, err := cs.Draft(r.Context(), userFrom(r), r.PathValue("backend"), r.PathValue("session"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, draftJSON{Text: text, UpdatedAt: at})
}

func (s *Server) handleSetDraft(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.chatStore(w, r)
	if !ok {
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if !decode(w, r, &body) {
		return
	}
	if len(body.Text) > maxDraft {
		errorJSON(w, http.StatusRequestEntityTooLarge, "The draft is longer than 64 KB")
		return
	}
	if err := cs.SetDraft(r.Context(), userFrom(r), r.PathValue("backend"), r.PathValue("session"), body.Text); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handlePin(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.chatStore(w, r)
	if !ok {
		return
	}
	var body struct {
		Pinned bool `json:"pinned"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := cs.SetPinned(r.Context(), userFrom(r), r.PathValue("backend"), r.PathValue("session"), body.Pinned); err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// maxPinOrder caps the chats one reorder names.
const maxPinOrder = 1000

func (s *Server) handlePinOrder(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.userChats(w)
	if !ok {
		return
	}
	var body struct {
		Order []struct {
			BackendID string `json:"backend_id"`
			SessionID string `json:"session_id"`
		} `json:"order"`
		// Pin names a chat to pin at its place in order, in the same change.
		Pin *struct {
			BackendID string `json:"backend_id"`
			SessionID string `json:"session_id"`
		} `json:"pin"`
	}
	if !decode(w, r, &body) {
		return
	}
	if len(body.Order) > maxPinOrder {
		errorJSON(w, http.StatusBadRequest, "too many chats")
		return
	}
	order := make([]hub.SessionRef, 0, len(body.Order))
	for _, x := range body.Order {
		if x.BackendID == "" || x.SessionID == "" {
			errorJSON(w, http.StatusBadRequest, "each chat needs backend_id and session_id")
			return
		}
		order = append(order, hub.SessionRef{BackendID: x.BackendID, SessionID: x.SessionID})
	}
	var err error
	if p := body.Pin; p != nil {
		if p.BackendID == "" || p.SessionID == "" {
			errorJSON(w, http.StatusBadRequest, "pin needs backend_id and session_id")
			return
		}
		err = cs.PinInOrder(r.Context(), userFrom(r), hub.SessionRef{BackendID: p.BackendID, SessionID: p.SessionID}, order)
	} else {
		err = cs.SetPinOrder(r.Context(), userFrom(r), order)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRead(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.chatStore(w, r)
	if !ok {
		return
	}
	var body struct {
		Unread bool      `json:"unread"`
		At     time.Time `json:"at"`
	}
	if !decode(w, r, &body) {
		return
	}
	user, backendID, sessionID := userFrom(r), r.PathValue("backend"), r.PathValue("session")
	var err error
	if body.Unread {
		err = cs.MarkUnread(r.Context(), user, backendID, sessionID)
	} else {
		err = cs.MarkRead(r.Context(), user, backendID, sessionID, body.At)
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// markPruner is a chat store that can drop the records of chats that are gone.
type markPruner interface {
	DeleteMarks(ctx context.Context, user string, refs []hub.SessionRef) error
}

// pruneEvery is how soon the hub asks again whether one marked chat that the
// list lacks still exists, after it could not tell; pruneKnownFor how soon
// after Hermes said the chat exists.
const (
	pruneEvery    = 5 * time.Minute
	pruneKnownFor = 6 * time.Hour
)

// nextPruneAsk is when the hub may ask about a marked chat again, after an
// answer that it exists or not, or err.
func nextPruneAsk(now time.Time, exists bool, err error) time.Time {
	if err == nil && exists {
		return now.Add(pruneKnownFor)
	}
	return now.Add(pruneEvery)
}

// pruneAsk is the most chats one list read asks Hermes about.
const pruneAsk = 20

// pruneMarks drops user's pins, read state and draft of a chat only when the
// chat's backend says by id that it does not have the chat (session.info
// answers not_found for a deleted one). A chat the list lacks is not deleted:
// Hermes lists the newest chats only, and a failed or capped read says
// nothing. Nothing is dropped for age or absence; an error or a chat that
// still exists keeps every record.
func (s *Server) pruneMarks(ctx context.Context, user string, ss []hub.Session, marks map[hub.SessionRef]hub.ChatMark) {
	mp, ok := s.chats.(markPruner)
	checker, ok2 := s.svc.(hub.SessionChecker)
	if !ok || !ok2 || len(marks) == 0 || len(ss) == 0 {
		return
	}
	listed := map[string]bool{}
	have := make(map[hub.SessionRef]bool, len(ss))
	for _, x := range ss {
		listed[x.BackendID] = true
		have[hub.SessionRef{BackendID: x.BackendID, SessionID: x.ID}] = true
	}
	now := time.Now()
	var ask []hub.SessionRef
	s.pruneMu.Lock()
	if s.checked == nil {
		s.checked = map[hub.SessionRef]time.Time{}
	}
	for ref := range marks {
		if !listed[ref.BackendID] || have[ref] || have[hub.SessionRef{BackendID: ref.BackendID, SessionID: parentSession(ref.SessionID)}] || len(ask) >= pruneAsk {
			continue
		}
		if next, ok := s.checked[ref]; ok && now.Before(next) {
			continue
		}
		s.checked[ref] = nextPruneAsk(now, false, nil)
		ask = append(ask, ref)
	}
	s.pruneMu.Unlock()
	var gone []hub.SessionRef
	for _, ref := range ask {
		exists, err := checker.SessionExists(ctx, user, ref.BackendID, parentSession(ref.SessionID))
		if err == nil && !exists {
			gone = append(gone, ref)
		}
		s.pruneMu.Lock()
		s.checked[ref] = nextPruneAsk(time.Now(), exists, err)
		s.pruneMu.Unlock()
	}
	if len(gone) == 0 {
		return
	}
	if err := mp.DeleteMarks(ctx, user, gone); err != nil {
		s.log.Warn("drop records of deleted chats", "error", err.Error())
		return
	}
	s.pruneMu.Lock()
	for _, ref := range gone {
		delete(s.checked, ref)
	}
	s.pruneMu.Unlock()
	s.log.Info("Dropped the records of chats Hermes reports deleted", "user", user, "chats", len(gone))
}

// marked adds the user's pins, unread state and what each chat waits for.
// Without a chat store the chats are unpinned and read. complete is false
// when the answer may lack what the user has: the chat marks could not be
// read (the chats then show unpinned), or the older chats could not (the
// pinned ones past the newest page may be missing).
func (s *Server) marked(ctx context.Context, user string, ss []hub.Session, fresh bool, also ...hub.SessionRef) (out []sessionJSON, complete, marksOK bool) {
	var (
		marks map[hub.SessionRef]hub.ChatMark
		base  time.Time
	)
	complete, marksOK = fresh, true
	if s.chats != nil {
		var err error
		if marks, base, err = s.chats.ChatMarks(ctx, user); err != nil {
			s.log.Warn("read chat marks", "error", err.Error())
			marks, complete, marksOK = nil, false, false
		}
	}
	if fresh {
		var whole bool
		ss, whole = s.withOlder(ctx, user, ss, marks, also)
		complete = complete && whole
		// Marks are dropped only on a list that holds every chat Hermes
		// has: a failed or capped read of the older chats says nothing
		// about whether they are gone.
		if marks != nil && whole {
			s.pruneMarks(ctx, user, ss, marks)
		}
	} else if marks != nil {
		// The newest page is the hub's copy while Hermes is slow (or away), and it holds none of the
		// older chats: with no earlier whole list to keep (a hub that just started, a first page),
		// the pinned chats would be missing until the next read. Look for them as far as a stale read
		// lets, never dropping marks for what that read does not find, and the list stays not whole.
		octx, cancel := context.WithTimeout(ctx, staleOlderWait)
		ss, _ = s.withOlder(octx, user, ss, marks, also)
		cancel()
	}
	out = make([]sessionJSON, 0, len(ss))
	for _, x := range ss {
		j := toJSON(x)
		if marks != nil {
			m := marks[hub.SessionRef{BackendID: x.BackendID, SessionID: x.ID}]
			j.Pinned, j.PinPos, j.Unread, j.Page = m.Pinned, m.PinPos, m.IsUnread(x, base), m.Page
		}
		out = append(out, j)
	}
	return out, complete, marksOK
}

// keptSidebars holds, per user, the last chat list that was whole: every
// chat Hermes listed, the older pinned ones and the user's marks.
type keptSidebars struct {
	mu sync.Mutex
	by map[string][]sessionJSON
}

func (k *keptSidebars) get(user string) []sessionJSON {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.by[user]
}

func (k *keptSidebars) put(user string, list []sessionJSON) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.by == nil {
		k.by = map[string][]sessionJSON{}
	}
	k.by[user] = slices.Clone(list)
}

// sidebar is the user's chat list for the page, and never a smaller one
// because a read failed: ss are the chats Hermes listed (ue, when set, names
// the backends whose list is the hub's copy or failed). When the answer
// could not be made whole, the chats of the last whole list that it lacks
// stand in for them: the pinned ones, and every chat of a backend that was
// not read, and the pins and unread state of the chats it has when the
// marks could not be read. A request that was canceled stores nothing.
func (s *Server) sidebar(ctx context.Context, user string, ss []hub.Session, ue *hub.UnreachableError, also ...hub.SessionRef) []sessionJSON {
	body, complete, marksOK := s.marked(ctx, user, ss, ue == nil, also...)
	if ctx.Err() != nil {
		return body
	}
	last := s.sidebars.get(user)
	if complete {
		s.sidebars.put(user, body)
		return body
	}
	if last == nil {
		return body
	}
	return keepLast(body, last, ue, !marksOK)
}

// keepLast adds to body the chats of last that it lacks and should have.
func keepLast(body, last []sessionJSON, ue *hub.UnreachableError, marksLost bool) []sessionJSON {
	type key struct{ b, id string }
	have := make(map[key]int, len(body))
	for i, x := range body {
		have[key{x.BackendID, x.ID}] = i
	}
	away := map[string]bool{}
	if ue != nil {
		for _, m := range []map[string]bool{ue.Stale, ue.Pending, ue.Down} {
			for id := range m {
				away[id] = true
			}
		}
		for id := range ue.Backends {
			away[id] = true
		}
	}
	out := slices.Clone(body)
	for _, x := range last {
		i, ok := have[key{x.BackendID, x.ID}]
		switch {
		case ok && marksLost:
			out[i].Pinned, out[i].PinPos, out[i].Unread, out[i].Page = x.Pinned, x.PinPos, x.Unread, x.Page
		case !ok && (x.Pinned || away[x.BackendID]):
			out = append(out, x)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out
}

// staleOlderWait is how long a list answered from the hub's copy waits to add the older pinned chats.
const staleOlderWait = 5 * time.Second

// maxAlso bounds the chats a page asks for by name.
const maxAlso = 8

// withOlder adds to ss, which holds only each backend's newest chats, the
// chats that must be listed whatever their age: the user's pinned chats and
// the ones in also. A chat Hermes does not have is left out. whole is false
// when the older chats could not be read, so ss may lack chats Hermes has.
func (s *Server) withOlder(ctx context.Context, user string, ss []hub.Session, marks map[hub.SessionRef]hub.ChatMark, also []hub.SessionRef) (out []hub.Session, whole bool) {
	f, ok := s.svc.(hub.SessionFinder)
	if !ok {
		return ss, true
	}
	have := make(map[hub.SessionRef]bool, len(ss))
	for _, x := range ss {
		have[hub.SessionRef{BackendID: x.BackendID, SessionID: x.ID}] = true
	}
	var need []hub.SessionRef
	for ref, m := range marks {
		if m.Pinned && !have[ref] {
			need = append(need, ref)
		}
	}
	for _, ref := range also {
		if !have[ref] && !slices.Contains(need, ref) {
			need = append(need, ref)
		}
	}
	if len(need) == 0 {
		return ss, true
	}
	found, err := f.FindSessions(ctx, user, need)
	if err != nil {
		s.log.Warn("find older chats", "error", err.Error())
	}
	if len(found) == 0 {
		return ss, err == nil
	}
	out = append(slices.Clone(ss), found...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].UpdatedAt.After(out[j].UpdatedAt) })
	return out, err == nil
}

// askedChats reads the chats a page asks the list to hold: ?also=backend/session.
func askedChats(r *http.Request) []hub.SessionRef {
	var out []hub.SessionRef
	for _, v := range r.URL.Query()["also"] {
		b, id, ok := strings.Cut(v, "/")
		if !ok || b == "" || id == "" || len(out) >= maxAlso {
			continue
		}
		out = append(out, hub.SessionRef{BackendID: b, SessionID: id})
	}
	return out
}

// actions returns the service's history actions, or answers 404.
func (s *Server) actions(w http.ResponseWriter) (hub.ChatActions, bool) {
	a, ok := s.svc.(hub.ChatActions)
	if !ok {
		errorJSON(w, http.StatusNotFound, "not available")
	}
	return a, ok
}

func (s *Server) handleCommands(w http.ResponseWriter, r *http.Request) {
	a, ok := s.actions(w)
	if !ok {
		return
	}
	cmds, err := a.Commands(r.Context(), userFrom(r), r.PathValue("backend"), r.PathValue("session"))
	if err != nil {
		s.fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, cmds)
}

func (s *Server) handleTranscript(w http.ResponseWriter, r *http.Request) {
	a, ok := s.actions(w)
	if !ok {
		return
	}
	t, err := a.Transcript(r.Context(), userFrom(r), r.PathValue("backend"), r.PathValue("session"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, t)
}

// handleEarlier answers one page of the rows before those a chat opened
// with (?before= the oldest row it shows, ?cursor= the page after the last).
func (s *Server) handleEarlier(w http.ResponseWriter, r *http.Request) {
	a, ok := s.actions(w)
	if !ok {
		return
	}
	before, err := strconv.ParseInt(r.URL.Query().Get("before"), 10, 64)
	if err != nil || before < 0 {
		s.fail(w, fmt.Errorf("%w: before is a row ID", hub.ErrBadValue))
		return
	}
	page, err := a.Earlier(r.Context(), userFrom(r), r.PathValue("backend"), r.PathValue("session"), before, r.URL.Query().Get("cursor"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, page)
}

type rewindJSON struct {
	promptJSON
	Removed int              `json:"removed"`
	Model   *hub.ModelChange `json:"model,omitempty"`
}

func (s *Server) handleRewind(w http.ResponseWriter, r *http.Request) {
	a, ok := s.actions(w)
	if !ok {
		return
	}
	var body struct {
		RowID    int64  `json:"row_id"`
		Text     string `json:"text"`
		Retry    bool   `json:"retry"`
		NoSend   bool   `json:"no_send"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
		Confirm  string `json:"confirm"`
	}
	if !decode(w, r, &body) {
		return
	}
	res, err := a.Rewind(r.Context(), userFrom(r), r.PathValue("backend"), r.PathValue("session"),
		hub.Rewind{RowID: body.RowID, Text: body.Text, Retry: body.Retry, NoSend: body.NoSend, Provider: body.Provider,
			Model: body.Model, Confirm: body.Confirm})
	switch {
	case errors.Is(err, hub.ErrNoUserMessage):
		errorJSON(w, http.StatusConflict, "This chat has no message of yours to go back to")
		return
	case err != nil:
		s.fail(w, err)
		return
	case res.Model != nil && res.Model.Status == hub.ModelConfirm:
		writeJSON(w, http.StatusOK, res.Model)
		return
	}
	if body.NoSend {
		writeJSON(w, http.StatusOK, rewoundJSON{Removed: res.Removed, Text: res.Text, At: res.At, Model: res.Model})
		return
	}
	writeJSON(w, http.StatusAccepted, rewindJSON{promptJSON: toPromptJSON(res.Prompt), Removed: res.Removed, Model: res.Model})
}

// rewoundJSON answers a rewind that sends nothing: how many rows Hermes
// took back, the message that goes back in the box and when.
type rewoundJSON struct {
	Removed int              `json:"removed"`
	Text    string           `json:"text"`
	At      time.Time        `json:"at"`
	Model   *hub.ModelChange `json:"model,omitempty"`
}

type branchJSON struct {
	BackendID string `json:"backend_id"`
	SessionID string `json:"session_id"`
}

// handleBranch copies a chat into a new one. On a backend with devices the
// new chat must run where its parent runs, or nowhere: Hermes records the
// parent on the new session, so the device plugin resolves it to the
// parent's binding. The hub checks that, and deletes a branch that would
// run anywhere else, so its tools never run on the Hermes server or the
// sandbox when the parent's run on a computer.
func (s *Server) handleBranch(w http.ResponseWriter, r *http.Request) {
	a, ok := s.actions(w)
	if !ok {
		return
	}
	var body struct {
		RowID  *int64 `json:"row_id"`
		Before *int64 `json:"before_row_id"`
		Title  string `json:"title"`
	}
	if !decode(w, r, &body) {
		return
	}
	user, backendID, sessionID := userFrom(r), r.PathValue("backend"), r.PathValue("session")
	placed := s.computers != nil && s.deviceBackendIDs[backendID]
	var parent hub.Place
	if placed {
		var err error
		if parent, err = s.computers.Place(r.Context(), user, backendID, sessionID); err != nil {
			s.fail(w, err)
			return
		}
	}
	var row int64
	if body.RowID != nil {
		row = *body.RowID
		if row <= 0 {
			errorJSON(w, http.StatusBadRequest, "row_id must be a positive number")
			return
		}
	}
	point := hub.BranchPoint{Through: row}
	if body.Before != nil {
		if row != 0 || *body.Before <= 0 {
			errorJSON(w, http.StatusBadRequest, "choose one positive branch point")
			return
		}
		point.Before = *body.Before
	}
	child, err := a.Branch(r.Context(), user, backendID, sessionID, point, body.Title)
	if err != nil {
		s.fail(w, err)
		return
	}
	if placed {
		p, err := s.computers.Place(r.Context(), user, backendID, child.ID)
		if err != nil || !samePlace(parent, p) {
			s.log.Warn("deleting a branch that would run elsewhere than its parent", "backend", backendID,
				"parent", sessionID, "branch", child.ID, "parent_place", parent.Kind, "branch_place", p.Kind)
			if derr := s.svc.DeleteSession(hub.WithDeleteVia(context.WithoutCancel(r.Context()), "hub: misplaced branch removed"), user, backendID, child.ID); derr != nil {
				s.log.Error("delete a misplaced branch", "backend", backendID, "branch", child.ID, "error", derr.Error())
			}
			errorJSON(w, http.StatusConflict, "The copy would not run where this chat runs, so the hub removed it. Try again")
			return
		}
	}
	writeJSON(w, http.StatusCreated, branchJSON{BackendID: child.BackendID, SessionID: child.ID})
}

// samePlace reports whether a branch at child runs where its parent runs,
// or nowhere. On a computer the branch must follow a binding of its
// lineage (Inherited), which is the parent's, and not one of its own. A
// sandbox's folder follows the session, so only its device counts.
func samePlace(parent, child hub.Place) bool {
	switch {
	case child.Kind == hub.PlaceNone:
		return true
	case child.Kind != parent.Kind:
		return false
	case child.Kind == hub.PlaceComputer:
		return child.Inherited && child.DeviceID == parent.DeviceID && child.Dir == parent.Dir
	case child.Kind == hub.PlaceSandbox:
		return child.DeviceID == parent.DeviceID
	}
	return true
}

func toPromptJSON(res hub.PromptResult) promptJSON {
	out := promptJSON{ID: res.ID, Status: promptSent, Notice: res.Notice, Steered: res.Steered}
	switch {
	case res.Held:
		out.Status, out.HeldUntil = promptHeld, res.HeldUntil
	case res.Deferred:
		out.Status = promptDeferred
	case res.Unconfirmed:
		out.Status, out.Output = promptUnconfirmed, res.Output
	case res.Command:
		out.Status, out.Output = promptCommand, res.Output
	}
	return out
}

// unknownCommand answers a slash command Hermes does not run from the hub,
// with Hermes' hint when it gave one.
func unknownCommand(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, hub.ErrUnknownCommand) {
		return false
	}
	msg := "The agent does not run this command from the hub"
	if hint, ok := strings.CutPrefix(err.Error(), hub.ErrUnknownCommand.Error()+": "); ok && hint != "" {
		msg += ". " + hint
	}
	errorJSON(w, http.StatusBadRequest, msg)
	return true
}

// parentSession is the chat a stored mark belongs to: a delegated child's
// read position is kept under "<session>#<subagent>".
func parentSession(id string) string {
	p, _, _ := strings.Cut(id, "#")
	return p
}
