package web

import (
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
	out, err := l.AllLeftovers(r.Context(), userFrom(r))
	if err != nil {
		s.leftoverFail(w, err)
		return
	}
	emptyItems(&out)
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
