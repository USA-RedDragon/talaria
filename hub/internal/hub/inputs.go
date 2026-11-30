package hub

import "context"

// PendingInput is one input Hermes holds for a session: queued for the next
// turn, or handed to the running turn and not read yet.
type PendingInput struct {
	ID           string `json:"id"`
	SubmissionID string `json:"submission_id,omitempty"`
	Status       string `json:"status,omitempty"`
}

// PendingInputs lists the inputs Hermes holds for a session, as the hub
// follows them. A page asks it to tell which of the messages it shows as
// waiting still wait.
type PendingInputs interface {
	PendingInputs(ctx context.Context, user, backendID, sessionID string) ([]PendingInput, error)
}
