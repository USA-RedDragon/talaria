package hub

import (
	"context"
	"errors"
)

// Who kept a leftover (Leftover.Kept).
const (
	KeptByUser  = "user"
	KeptByAgent = "agent"
)

// LeftoverDecision is what the agent decided for a path it left: keep or
// hand_over, with its reason.
type LeftoverDecision struct {
	Action string `json:"action"`
	Reason string `json:"reason"`
}

// Leftover is a file or folder an agent of a chat created that still
// exists. Chat is the plugin's key of the chat (the root of its
// compression chain), SessionID the chat's live session to open. By is
// the creator's internal ID and ByName the subagent's task name, or ""
// for the chat's own agent. Time is when it was made, in Unix seconds.
// User is "keep" once the user kept it.
type Leftover struct {
	BackendID string            `json:"backend_id"`
	Chat      string            `json:"chat"`
	SessionID string            `json:"session_id"`
	ChatTitle string            `json:"chat_title"`
	Path      string            `json:"path"`
	Dir       bool              `json:"dir"`
	Size      int64             `json:"size"`
	Time      float64           `json:"time"`
	By        string            `json:"by"`
	ByName    string            `json:"by_name"`
	Tool      string            `json:"tool"`
	Command   string            `json:"command"`
	Decision  *LeftoverDecision `json:"decision"`
	User      string            `json:"user,omitempty"`
	// Kept is who kept it, from the leftovers record: KeptByUser, KeptByAgent
	// (a keep decision, not a hand over) or "" while it is undecided.
	Kept    string `json:"kept,omitempty"`
	Machine string `json:"machine"`
}

// LeftoverReport is a list of leftovers, biggest first, and the backends
// that could not list theirs, by name, with why.
type LeftoverReport struct {
	Items     []Leftover        `json:"items"`
	TotalSize int64             `json:"total_size"`
	Errors    map[string]string `json:"errors,omitempty"`
}

// Leftovers lists and clears the files and folders agents created. Every
// method fails with ErrForbidden when user may not use the backend.
type Leftovers interface {
	// AllLeftovers lists the leftovers of every backend user may use.
	// A backend whose plugin has no list is left out without an error.
	AllLeftovers(ctx context.Context, user string) (LeftoverReport, error)
	// ChatLeftovers lists the leftovers of one chat, by any of its
	// session IDs. ErrFilesTooOld: the backend's plugin has no list.
	ChatLeftovers(ctx context.Context, user, backendID, sessionID string) (LeftoverReport, error)
	// DeleteLeftover deletes one path of a chat. ErrLeftoverUnknown,
	// ErrMediaOffline, or ErrLeftoverRefused wrapping why.
	DeleteLeftover(ctx context.Context, user, backendID, chat, path string) error
	// KeepLeftovers marks paths of a chat as kept and returns those it
	// marked.
	KeepLeftovers(ctx context.Context, user, backendID, chat string, paths []string) ([]string, error)
}

// Leftover errors. ErrLeftoverRefused wraps the reason for the user.
var (
	ErrLeftoverUnknown = errors.New("that path is not one this chat's agents created, or it is gone")
	ErrLeftoverRefused = errors.New("not deleted")
)

// LeftoverTidy is the plugin's Tidy up request for one chat: the text of a
// short review turn, to submit to SessionID as an injected message of Kind.
type LeftoverTidy struct {
	Chat      string `json:"chat"`
	SessionID string `json:"session_id"`
	Kind      string `json:"kind"`
	Text      string `json:"text"`
}

// ErrNothingToReview is a chat with no leftovers to review.
var ErrNothingToReview = errors.New("this chat has no leftovers")

// LeftoverTidier builds the Tidy up review of a chat. Nothing is submitted
// or deleted by it.
type LeftoverTidier interface {
	TidyLeftovers(ctx context.Context, user, backendID, chat string) (LeftoverTidy, error)
}

// Where a leftovers review is.
const (
	ReviewIdle    = "idle"
	ReviewQueued  = "queued"
	ReviewRunning = "running"
	ReviewFailed  = "failed"
)

// ReviewState is where a chat's leftovers review is. Message says why a
// review failed.
type ReviewState struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

// LeftoverReviews submits the Tidy up review to a chat and reports where it
// is. A chat that runs a turn is not an error: the review waits for the
// turn's end.
type LeftoverReviews interface {
	// ReviewLeftovers submits text as an injected message of kind: now
	// (ReviewRunning) or when the chat's turn ends (ReviewQueued).
	ReviewLeftovers(ctx context.Context, user, backendID, sessionID, kind, text string) (ReviewState, error)
	// ReviewState is where the session's review is.
	ReviewState(ctx context.Context, user, backendID, sessionID string) (ReviewState, error)
}
