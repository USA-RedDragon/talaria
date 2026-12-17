package hub

import (
	"context"
	"encoding/json"
)

// SubagentStreams tells a reader of a subagent's steps when there may be new
// ones: the chat's event stream reported on the subagent.
type SubagentStreams interface {
	// WatchSubagent returns a channel that gets a value after the chat's
	// stream reported on the subagent, and a func that ends the watch.
	WatchSubagent(ctx context.Context, user, backendID, sessionID, subagentID string) (<-chan struct{}, func(), error)
}

// SubagentStreamPages can sync a page at a time, so the stream can flush
// the first steps before walking the rest of a long transcript. More also
// covers a continuation cursor whose next page may be empty.
type SubagentStreamPages interface {
	SubagentStreamPage(ctx context.Context, k SubagentKey, epoch, after int64) (SubagentEvents, error)
}

// SubagentToolOutputs reads the whole result of one tool call of a
// subagent, which its steps carry cut to MaxStepResult.
type SubagentToolOutputs interface {
	// SubagentToolOutput returns {"content": ...} for the call, or
	// ErrNoToolOutput.
	SubagentToolOutput(ctx context.Context, user, backendID, sessionID, subagentID, callID string) (json.RawMessage, error)
}
