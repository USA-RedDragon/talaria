package hub

import (
	"context"
	"encoding/json"
)

type HostRuleCall struct {
	ConnectionID string
	Model        string
	Refresh      bool
	Body         json.RawMessage
}

type HostRules interface {
	HostRules(ctx context.Context, user, backendID string, call HostRuleCall) (json.RawMessage, error)
}

type HostRuleError struct {
	Status   int     `json:"-"`
	Code     string  `json:"error"`
	Message  string  `json:"message"`
	Revision *uint64 `json:"revision,omitempty"`
}

func (e *HostRuleError) Error() string { return e.Message }
