package web

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

func (s *Server) handleHostRules(w http.ResponseWriter, r *http.Request) {
	service, ok := s.models.(hub.HostRules)
	if !ok {
		writeJSON(w, http.StatusNotFound, &hub.HostRuleError{Code: "host_rules_unsupported", Message: "This agent does not support allowed hosts."})
		return
	}
	var call hub.HostRuleCall
	if r.Method == http.MethodPut {
		if !s.isModelAdmin(r) {
			errorJSON(w, http.StatusForbidden, "Only an admin may change allowed hosts")
			return
		}
		if !decode(w, r, &call.Body) {
			return
		}
	} else {
		q := r.URL.Query()
		call.ConnectionID, call.Model = q.Get("connection_id"), q.Get("model")
		if (q.Has("connection_id") || q.Has("model")) && (call.ConnectionID == "" || call.Model == "") {
			errorJSON(w, http.StatusBadRequest, "Provide both the connection and exact model.")
			return
		}
		call.Refresh = q.Get("refresh") == "true"
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	out, err := service.HostRules(ctx, userFrom(r), r.PathValue("backend"), call)
	var refusal *hub.HostRuleError
	switch {
	case errors.As(err, &refusal):
		writeJSON(w, refusal.Status, refusal)
	case err != nil:
		s.modelFail(w, err)
	default:
		writeJSON(w, http.StatusOK, out)
	}
}
