package web

import (
	"errors"
	"net/http"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// handleSubagents reads (GET) or changes (PUT) a chat's Subagents setting
// and, on a plugin with model profiles, its profile and what it changed
// for itself: PUT takes one of {"choice"}, {"profile"}, {"route_auto"},
// {"route_descriptions"} or {"auxiliary"}. A backend without the
// subagent-routes plugin answers 404, and the page then shows no
// Subagents picker.
func (s *Server) handleSubagents(w http.ResponseWriter, r *http.Request) {
	if s.subagents == nil {
		errorJSON(w, http.StatusNotFound, hub.ErrNoSubagentRoutes.Error())
		return
	}
	backend, session := r.PathValue("backend"), r.PathValue("session")
	var out hub.Subagents
	var err error
	if r.Method == http.MethodPut {
		var body hub.SubagentsChange
		if !decode(w, r, &body) {
			return
		}
		if body.Kinds() != 1 {
			errorJSON(w, http.StatusBadRequest, "make one change at a time")
			return
		}
		out, err = s.subagents.ChangeChatSubagents(r.Context(), userFrom(r), backend, session, body)
	} else {
		out, err = s.subagents.ChatSubagents(r.Context(), userFrom(r), backend, session)
	}
	switch {
	case errors.Is(err, hub.ErrNoSubagentRoutes):
		errorJSON(w, http.StatusNotFound, hub.ErrNoSubagentRoutes.Error())
	case err != nil:
		s.fail(w, err)
	default:
		writeJSON(w, http.StatusOK, out)
	}
}
