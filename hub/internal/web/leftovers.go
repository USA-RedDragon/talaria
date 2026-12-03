package web

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// leftoverRoutes adds the Leftovers page's list and the end-of-task card's
// list, delete and keep.
func (s *Server) leftoverRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/leftovers", s.api(s.handleAllLeftovers))
	mux.Handle("GET /api/leftovers/{backend}", s.api(s.handleChatLeftovers))
	mux.Handle("POST /api/leftovers/{backend}/delete", s.api(s.handleDeleteLeftover))
	mux.Handle("POST /api/leftovers/{backend}/keep", s.api(s.handleKeepLeftovers))
	mux.Handle("POST /api/leftovers/{backend}/tidy", s.api(s.handleTidyLeftovers))
	mux.Handle("GET /api/leftovers/{backend}/tidy", s.api(s.handleTidyState))
}

func (s *Server) hasLeftovers() bool {
	_, ok := s.insights.(hub.Leftovers)
	return ok
}

func (s *Server) leftovers(w http.ResponseWriter) (hub.Leftovers, bool) {
	l, ok := s.insights.(hub.Leftovers)
	if !ok {
		errorJSON(w, http.StatusNotFound, "this hub does not list leftovers")
	}
	return l, ok
}

func (s *Server) leftoverFail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, hub.ErrLeftoverUnknown):
		errorJSON(w, http.StatusNotFound, "Not found: it is not a path this chat's agents created, or it is already gone")
	case errors.Is(err, hub.ErrMediaOffline):
		errorJSON(w, http.StatusConflict, "The computer is offline")
	case errors.Is(err, hub.ErrLeftoverRefused):
		_, msg, _ := strings.Cut(err.Error(), ": ")
		errorJSON(w, http.StatusUnprocessableEntity, msg)
	case errors.Is(err, hub.ErrNothingToReview):
		errorJSON(w, http.StatusNotFound, "Nothing to tidy: this chat has no leftovers")
	case errors.Is(err, hub.ErrFilesTooOld):
		s.filesFail(w, err)
	default:
		s.fail(w, err)
	}
}

func emptyItems(out *hub.LeftoverReport) {
	if out.Items == nil {
		out.Items = []hub.Leftover{}
	}
}

func (s *Server) handleAllLeftovers(w http.ResponseWriter, r *http.Request) {
	l, ok := s.leftovers(w)
	if !ok {
		return
	}
	user := userFrom(r)
	out, err := s.swr.leftovers.get(r.Context(), user, "", func(ctx context.Context) (hub.LeftoverReport, bool, error) {
		out, err := l.AllLeftovers(ctx, user)
		emptyItems(&out)
		return out, true, err
	})
	if err != nil {
		s.leftoverFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleChatLeftovers(w http.ResponseWriter, r *http.Request) {
	l, ok := s.leftovers(w)
	if !ok {
		return
	}
	sid := r.URL.Query().Get("session")
	if sid == "" {
		errorJSON(w, http.StatusBadRequest, "session is required")
		return
	}
	out, err := l.ChatLeftovers(r.Context(), userFrom(r), r.PathValue("backend"), sid)
	if err != nil {
		s.leftoverFail(w, err)
		return
	}
	emptyItems(&out)
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleDeleteLeftover(w http.ResponseWriter, r *http.Request) {
	l, ok := s.leftovers(w)
	if !ok {
		return
	}
	var body struct {
		Chat string `json:"chat"`
		Path string `json:"path"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body) != nil || body.Chat == "" || body.Path == "" {
		errorJSON(w, http.StatusBadRequest, "chat and path are required")
		return
	}
	if err := l.DeleteLeftover(r.Context(), userFrom(r), r.PathValue("backend"), body.Chat, body.Path); err != nil {
		s.leftoverFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (s *Server) handleKeepLeftovers(w http.ResponseWriter, r *http.Request) {
	l, ok := s.leftovers(w)
	if !ok {
		return
	}
	var body struct {
		Chat  string   `json:"chat"`
		Paths []string `json:"paths"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body) != nil || body.Chat == "" || len(body.Paths) == 0 {
		errorJSON(w, http.StatusBadRequest, "chat and paths are required")
		return
	}
	kept, err := l.KeepLeftovers(r.Context(), userFrom(r), r.PathValue("backend"), body.Chat, body.Paths)
	if err != nil {
		s.leftoverFail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string][]string{"kept": kept})
}

// handleTidyLeftovers asks the chat's agent to review its leftovers: the
// plugin builds the review, the hub submits it as the chat's injected
// message, now or, while the chat runs a turn, when the turn ends. A busy
// chat is no error.
func (s *Server) handleTidyLeftovers(w http.ResponseWriter, r *http.Request) {
	t, ok := s.insights.(hub.LeftoverTidier)
	rv, ok2 := s.svc.(hub.LeftoverReviews)
	if !ok || !ok2 {
		errorJSON(w, http.StatusNotFound, "this hub cannot tidy leftovers")
		return
	}
	var body struct {
		Chat string `json:"chat"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body) != nil || body.Chat == "" {
		errorJSON(w, http.StatusBadRequest, "chat is required")
		return
	}
	user, backend := userFrom(r), r.PathValue("backend")
	req, err := t.TidyLeftovers(r.Context(), user, backend, body.Chat)
	if err != nil {
		s.leftoverFail(w, err)
		return
	}
	st, err := rv.ReviewLeftovers(context.WithoutCancel(r.Context()), user, backend, req.SessionID, req.Kind, req.Text)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"state": st.State, "session_id": req.SessionID})
}

// handleTidyState says where a chat's leftovers review is: idle, queued
// behind the chat's turn, running or failed.
func (s *Server) handleTidyState(w http.ResponseWriter, r *http.Request) {
	rv, ok := s.svc.(hub.LeftoverReviews)
	if !ok {
		errorJSON(w, http.StatusNotFound, "this hub cannot tidy leftovers")
		return
	}
	sid := r.URL.Query().Get("session")
	if sid == "" {
		errorJSON(w, http.StatusBadRequest, "session is required")
		return
	}
	st, err := rv.ReviewState(r.Context(), userFrom(r), r.PathValue("backend"), sid)
	if err != nil {
		s.fail(w, err)
		return
	}
	if st.State != hub.ReviewQueued && st.State != hub.ReviewRunning {
		// A review that ended changed the leftovers without a request of the
		// page's: the read of what is left after it must be a new one.
		s.swr.leftovers.invalidate(userFrom(r))
	}
	writeJSON(w, http.StatusOK, st)
}
