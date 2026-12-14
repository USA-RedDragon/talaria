package web

import (
	"errors"
	"io"
	"net/http"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// modelSettingsRoutes serves the Profiles and Subagent routes settings of a
// backend. Any user of the backend reads both and changes profiles; only a
// models admin of the backend changes routes.
func (s *Server) modelSettingsRoutes(mux *http.ServeMux) {
	const base = "/api/backends/{backend}"
	mux.Handle("GET "+base+"/model-settings", s.api(s.modelSettingsCall("", false)))
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		withName := m != http.MethodPost
		suffix := ""
		if withName {
			suffix = "/{name}"
		}
		mux.Handle(m+" "+base+"/routes"+suffix, s.api(s.modelSettingsCall("/routes", true)))
		if withName {
			suffix = "/{id}"
		}
		mux.Handle(m+" "+base+"/profiles"+suffix, s.api(s.modelSettingsCall("/profiles", false)))
	}
}

// modelSettingsCall forwards the request to the backend's plugin under
// prefix plus the name or id of the path. admin: only a models admin of
// the backend may.
func (s *Server) modelSettingsCall(prefix string, admin bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.modelSet == nil {
			errorJSON(w, http.StatusNotFound, hub.ErrNoSubagentRoutes.Error())
			return
		}
		if admin && !s.isModelAdmin(r) {
			errorJSON(w, http.StatusForbidden, "Only an admin may change subagent routes")
			return
		}
		path := prefix
		if v := r.PathValue("name") + r.PathValue("id"); v != "" {
			path += "/" + v
		}
		var body []byte
		if r.Method != http.MethodGet && r.Method != http.MethodDelete {
			if r.Header.Get("Content-Type") != "application/json" {
				errorJSON(w, http.StatusUnsupportedMediaType, "JSON body required")
				return
			}
			var err error
			if body, err = io.ReadAll(io.LimitReader(r.Body, 1<<20)); err != nil {
				errorJSON(w, http.StatusBadRequest, "bad JSON body")
				return
			}
		}
		out, err := s.modelSet.ModelSettings(r.Context(), userFrom(r), r.PathValue("backend"), r.Method, path, body)
		var se *hub.ModelSettingsError
		switch {
		case errors.As(err, &se):
			writeJSON(w, se.Status, map[string]string{"error": se.Error(), "code": se.Code})
		case errors.Is(err, hub.ErrNoSubagentRoutes):
			errorJSON(w, http.StatusNotFound, hub.ErrNoSubagentRoutes.Error())
		case err != nil:
			s.fail(w, err)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(append([]byte(out), '\n'))
		}
	}
}
