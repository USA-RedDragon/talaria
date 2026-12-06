package hub

import (
	"context"
	"encoding/json"
	"errors"
)

// ErrNoCompanion is a backend that predates the Companion: it answers each
// companion.* method with method-not-found. The hub then shows no Companion.
var ErrNoCompanion = errors.New("this agent has no Companion")

// Companion reaches the user's Companion on their backend. The gateway's
// answers pass through as they are; the hub adds only the backend they came
// from.
type Companion interface {
	// CompanionCall runs one companion.* method for user. backendID names
	// the backend, or is "" for the first of the user's backends that has a
	// Companion. It fails with ErrNoCompanion when none has, and returns the
	// backend that answered.
	CompanionCall(ctx context.Context, user, backendID, method string, params map[string]any) (string, json.RawMessage, error)
}
