package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/readpos"
)

// maxReadPages bounds the pages one /read request reads.
const maxReadPages = readpos.DefaultMaxPages

// readPageRows is how many rows each of those pages has.
const readPageRows = gateway.MaxTranscriptPage

func (s *Server) lastReadRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/sessions/{backend}/{session}/read", s.api(s.handleReadGet))
	mux.Handle("PUT /api/sessions/{backend}/{session}/read", s.api(s.handleReadPut))
}

// readState is the one flat object GET and PUT /read answer and read.changed
// carries.
type readState struct {
	BackendID  string `json:"backend_id"`
	SessionID  string `json:"session_id"`
	SubagentID string `json:"subagent_id,omitempty"`
	Key        string `json:"key"`
	RowID      int64  `json:"row_id"`
	Hash       string `json:"hash"`
	History    string `json:"history"`
	NextKey    string `json:"next_key"`
	NextRowID  int64  `json:"next_row_id"`
	NextHash   string `json:"next_hash"`
	State      string `json:"state"`
	Unread     bool   `json:"unread"`
	SeenAt     int64  `json:"seen_at"`
	ClientID   string `json:"client_id,omitempty"`
	Accepted   *bool  `json:"accepted,omitempty"`
	Reason     string `json:"reason,omitempty"`
}

// formatKey and parseKey turn a row key into the opaque string the page echoes.
func formatKey(k hub.ReadKey) string {
	if k.IsZero() {
		return ""
	}
	return strconv.FormatInt(k.RowID, 10) + "." + k.Hash
}

func parseKey(s string) (hub.ReadKey, bool) {
	id, hash, ok := strings.Cut(s, ".")
	n, err := strconv.ParseInt(id, 10, 64)
	if !ok || err != nil || n <= 0 || hash == "" || len(hash) > 64 {
		return hub.ReadKey{}, false
	}
	return hub.ReadKey{RowID: n, Hash: hash}, true
}

// readTarget is the chat a /read request is about. The store keeps a child
// under "<session>#<subagent>".
type readTarget struct {
	user, backend, session, sub string
}

func (t readTarget) storeID() string {
	if t.sub == "" {
		return t.session
	}
	return t.session + "#" + t.sub
}

func (s *Server) readTargetOf(r *http.Request) readTarget {
	return readTarget{user: userFrom(r), backend: r.PathValue("backend"), session: r.PathValue("session"), sub: r.URL.Query().Get("subagent")}
}

// pageSource is a readpos.Pager over the service's stored rows.
type pageSource struct {
	p       hub.RowPager
	t       readTarget
	opening *openingRows
}

func (ps pageSource) Page(ctx context.Context, cursor string, latest bool) ([]json.RawMessage, string, error) {
	order := gateway.OrderOldest
	if latest {
		order = gateway.OrderLatest
	}
	rows, next, err := ps.p.TranscriptPage(ctx, ps.t.user, ps.t.backend, ps.t.session, ps.t.sub, cursor, order, readPageRows)
	if ps.opening != nil && latest && err == nil {
		ps.opening.add(rows, next)
	}
	return rows, next, err
}

func (s *Server) readPager(t readTarget, opening *openingRows) *pageSource {
	pager, ok := s.svc.(hub.RowPager)
	if !ok {
		return nil
	}
	return &pageSource{p: pager, t: t, opening: opening}
}

func (ps *pageSource) source() readpos.Source {
	if ps == nil {
		return nil
	}
	return readpos.NewSource(ps, maxReadPages)
}

// readSnapshot resolves where the user is in the chat and fills a readState.
func (s *Server) readSnapshot(ctx context.Context, cs hub.ChatStore, t readTarget, src readpos.Source, opening *openingRows) (readState, error) {
	out := readState{BackendID: t.backend, SessionID: t.session, SubagentID: t.sub, State: string(readpos.None)}
	marks, base, err := cs.ChatMarks(ctx, t.user)
	if err != nil {
		return out, err
	}
	m := marks[hub.SessionRef{BackendID: t.backend, SessionID: t.storeID()}]
	out.Unread = m.Unread
	if !m.SeenAt.IsZero() {
		out.SeenAt = m.SeenAt.UnixMilli()
	}
	out.Key, out.RowID, out.Hash = formatKey(m.ReadKey), m.ReadKey.RowID, m.ReadKey.Hash
	if src == nil {
		return out, nil
	}
	if opening != nil {
		opening.seed(m, base)
	}
	pos, err := readpos.Resolve(ctx, src, m, base)
	if err != nil {
		// A transcript too long to look through, or one that cannot be read
		// now, leaves the saved key as it is and opens at the bottom.
		// The saved key stays; it is reported as saved but unverified, with no next row.
		if !m.ReadKey.IsZero() {
			out.State = string(readpos.Saved)
		}
		return out, nil //nolint:nilerr // an unreadable transcript is not an error of the read position
	}
	out.State = string(pos.State)
	out.Key, out.RowID, out.Hash = formatKey(pos.Key), pos.Key.RowID, pos.Key.Hash
	if pos.Next.ID != 0 {
		nk := hub.ReadKey{RowID: pos.Next.ID, Hash: pos.Next.Hash}
		out.NextKey, out.NextRowID, out.NextHash = formatKey(nk), nk.RowID, nk.Hash
	}
	// Unread is a reminder the user set, or a reply past the read position.
	out.Unread = m.Unread || out.NextKey != ""
	return out, nil
}

func (s *Server) handleReadGet(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.chatStore(w, r)
	if !ok {
		return
	}
	t := s.readTargetOf(r)
	var opening *openingRows
	switch r.URL.Query().Get("window") {
	case "1":
		opening = &openingRows{before: historyDefault, after: historyDefault}
	case "tail":
		opening = &openingRows{after: 50}
	}
	pager := s.readPager(t, opening)
	st, err := s.readSnapshot(r.Context(), cs, t, pager.source(), opening)
	if err != nil {
		s.fail(w, err)
		return
	}
	var window *historyJSON
	if opening != nil {
		window = opening.window(r.Context(), pager, st)
	}
	writeJSON(w, http.StatusOK, struct {
		readState
		Window *historyJSON `json:"window,omitempty"`
	}{st, window})
}

func (s *Server) handleReadPut(w http.ResponseWriter, r *http.Request) {
	cs, ok := s.chatStore(w, r)
	if !ok {
		return
	}
	var body struct {
		Key      string `json:"key"`
		ClientID string `json:"client_id"`
		Unread   *bool  `json:"unread"`
		Mark     string `json:"mark"`
	}
	if !decode(w, r, &body) {
		return
	}
	t := s.readTargetOf(r)
	ctx := r.Context()
	src := s.readPager(t, nil).source()
	accepted, reason := true, ""
	switch {
	case body.Unread != nil && *body.Unread:
		if err := cs.MarkUnread(ctx, t.user, t.backend, t.storeID()); err != nil {
			s.fail(w, err)
			return
		}
	case (body.Unread != nil && !*body.Unread) || body.Mark == "read":
		k, found, err := s.latestReply(ctx, t)
		if err != nil {
			s.fail(w, err)
			return
		}
		if found {
			if _, err := cs.AdvanceRead(ctx, t.user, t.backend, t.storeID(), k, true); err != nil {
				s.fail(w, err)
				return
			}
		}
		if err := cs.MarkRead(ctx, t.user, t.backend, t.storeID(), time.Now()); err != nil {
			s.fail(w, err)
			return
		}
	case body.Key != "":
		k, ok := parseKey(body.Key)
		if !ok {
			errorJSON(w, http.StatusBadRequest, "key is not a row key")
			return
		}
		if src == nil {
			errorJSON(w, http.StatusNotFound, "the hub cannot read rows")
			return
		}
		good, err := readpos.Verify(ctx, src, k)
		switch {
		case err != nil:
			// Cannot verify: a partial or failed read never advances.
			accepted, reason = false, "unverified"
		case !good:
			accepted, reason = false, "history"
		default:
			_, more, nerr := src.FirstReplyAfter(ctx, k.RowID)
			if nerr != nil {
				accepted, reason = false, "unverified"
				break
			}
			moved, err := cs.AdvanceRead(ctx, t.user, t.backend, t.storeID(), k, !more)
			if err != nil {
				s.fail(w, err)
				return
			}
			if !moved {
				accepted, reason = false, "stale"
			}
		}
	default:
		errorJSON(w, http.StatusBadRequest, "send a key, unread or mark")
		return
	}
	st, err := s.readSnapshot(ctx, cs, t, src, nil)
	if err != nil {
		s.fail(w, err)
		return
	}
	st.ClientID, st.Accepted, st.Reason = body.ClientID, &accepted, reason
	if accepted {
		s.publishRead(ctx, t, st)
	}
	writeJSON(w, http.StatusOK, st)
}

// latestReply finds the newest reply of the chat from its last page.
func (s *Server) latestReply(ctx context.Context, t readTarget) (hub.ReadKey, bool, error) {
	pager, ok := s.svc.(hub.RowPager)
	if !ok {
		return hub.ReadKey{}, false, nil
	}
	rows, _, err := pager.TranscriptPage(ctx, t.user, t.backend, t.session, t.sub, "", gateway.OrderLatest, readPageRows)
	if err != nil {
		return hub.ReadKey{}, false, fmt.Errorf("read the newest rows: %w", err)
	}
	for i := len(rows) - 1; i >= 0; i-- {
		if row, ok := readpos.ToRow(rows[i]); ok && row.Reply {
			return hub.ReadKey{RowID: row.ID, Hash: row.Hash}, true, nil
		}
	}
	return hub.ReadKey{}, false, nil
}
