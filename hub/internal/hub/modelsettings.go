package hub

import (
	"context"
	"encoding/json"
	"fmt"
)

// ModelSettingsError is a refusal of the subagent-routes plugin to a
// change of routes or profiles: the plugin's own status, code and text.
type ModelSettingsError struct {
	Status  int
	Code    string
	Message string
}

func (e *ModelSettingsError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("subagent-routes plugin: %d %s", e.Status, e.Code)
}

// ModelSettings reads and changes a backend's subagent routes and model
// profiles through its subagent-routes plugin. The hub keeps nothing: path
// is "" (read both lists), "/routes", "/routes/{name}", "/profiles" or
// "/profiles/{id}", and the answer is the plugin's settings document.
type ModelSettings interface {
	ModelSettings(ctx context.Context, user, backendID, method, path string, body []byte) (json.RawMessage, error)
}
