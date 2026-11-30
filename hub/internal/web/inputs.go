package web

import (
	"net/http"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// handleInputs lists the inputs Hermes holds for a chat, so a page can
// tell which of the messages it shows as waiting still wait.
func (s *Server) handleInputs(w http.ResponseWriter, r *http.Request) {
	p, ok := s.svc.(hub.PendingInputs)
	if !ok {
		errorJSON(w, http.StatusNotFound, "this hub does not list pending inputs")
		return
	}
	list, err := p.PendingInputs(r.Context(), userFrom(r), r.PathValue("backend"), r.PathValue("session"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pending": list})
}
