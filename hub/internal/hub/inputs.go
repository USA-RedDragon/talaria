package hub

import "context"

// PendingInput is one input Hermes holds for a session: queued for the next
// turn, or handed to the running turn and not read yet.
// Withdrawn is an input a Stop took back: its client returns the text to
// its message box.
type Withdrawn struct {
	// Kind is "queued" for a message that waited its turn and "steer" for
	// one handed to the running turn that did not read it.
	Kind string `json:"kind"`
	// ID is the admission of the input, SubmissionID the ID its sender gave
	// it; either may be empty.
	ID           string `json:"id,omitempty"`
	SubmissionID string `json:"submission_id,omitempty"`
	Text         string `json:"text"`
}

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
