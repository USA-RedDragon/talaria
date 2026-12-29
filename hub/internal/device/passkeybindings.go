package device

import (
	"context"
	"net/http"
	"net/url"
)

func (s *Server) PasskeyBindings(ctx context.Context, user, deviceID string) (string, []string, error) {
	d, b, err := s.computer(ctx, user, deviceID)
	if err != nil {
		return "", nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, pluginTimeout)
	defer cancel()
	var out struct {
		Sessions []string `json:"sessions"`
	}
	if err = b.plugin.call(ctx, http.MethodGet, "/devices/"+url.PathEscape(d.ID)+"/passkey-bindings", nil, &out); err != nil {
		return "", nil, loginGrantError(err)
	}
	return d.BackendID, out.Sessions, nil
}
