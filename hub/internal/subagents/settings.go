package subagents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

var _ hub.ModelSettings = (*Service)(nil)

// ModelSettings forwards a read or change of a backend's subagent routes
// and model profiles to its plugin. Whether the user may make the change is
// the caller's to decide; this only checks the user may use the backend.
func (s *Service) ModelSettings(ctx context.Context, user, backendID, method, path string, body []byte) (json.RawMessage, error) {
	if err := s.o.Access.Allowed(ctx, user, backendID); err != nil {
		return nil, err
	}
	r := s.o.Requesters[backendID]
	if r == nil {
		return nil, hub.ErrNoSubagentRoutes
	}
	target := PluginBase + "/settings"
	if path != "" {
		segs := strings.Split(strings.TrimPrefix(path, "/"), "/")
		for i, g := range segs {
			segs[i] = url.PathEscape(g)
		}
		target = PluginBase + "/" + strings.Join(segs, "/")
	}
	cctx, cancel := context.WithTimeout(ctx, s.o.Timeout)
	defer cancel()
	resp, err := r.Request(cctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("subagent-routes plugin unavailable: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, fmt.Errorf("subagent-routes plugin unavailable: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var raw struct {
			Error   any    `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &raw)
		code, _ := raw.Error.(string)
		if code == "" && (resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed) {
			return nil, hub.ErrNoSubagentRoutes
		}
		return nil, &hub.ModelSettingsError{Status: resp.StatusCode, Code: code, Message: raw.Message}
	}
	if !json.Valid(data) {
		return nil, errors.New("subagent-routes plugin: bad answer")
	}
	return data, nil
}
