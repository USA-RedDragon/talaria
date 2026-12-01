package hub

import (
	"context"
	"time"
)

// Events about a slash command the hub holds until the chat's turn ends
// (/compress). Data is a HeldInput: ID is the command's submission ID, Text
// the command, Message the result for command.done.
const (
	// KindCommandQueued reports a command that waits for the turn to end.
	KindCommandQueued = "command.queued"
	// KindCommandStarted reports that the turn ended and the command runs.
	KindCommandStarted = "command.started"
	// KindCommandDone reports a command that ran: Message is its result.
	KindCommandDone = "command.done"
	// KindCommandCancelled reports a command the user took back before it
	// ran (Stop, or cancel).
	KindCommandCancelled = "command.cancelled"
)

// QueuedCommand is a slash command that waits for its chat's turn to end.
type QueuedCommand struct {
	ID   string    `json:"id"`
	Text string    `json:"text"`
	At   time.Time `json:"at"`
}

// CommandRef names a chat that has queued commands.
type CommandRef struct {
	BackendID string
	SessionID string
}

// CommandQueue keeps the slash commands that wait for a turn to end, for
// every replica and across restarts, so a page that reloads still shows
// them and the command still runs once.
type CommandQueue interface {
	// Commands lists the chat's queued commands, oldest first.
	Commands(ctx context.Context, backendID, sessionID string) ([]QueuedCommand, error)
	// AddCommand queues c. It reports false when a command with the same ID
	// is queued already (a page that sent it twice).
	AddCommand(ctx context.Context, backendID, sessionID string, c QueuedCommand) (bool, error)
	// TakeCommand removes the command with this ID, or the oldest when id
	// is "". Of several callers, one gets it: that is what makes it run once.
	TakeCommand(ctx context.Context, backendID, sessionID, id string) (QueuedCommand, bool, error)
	// CommandChats lists the chats that have queued commands.
	CommandChats(ctx context.Context) ([]CommandRef, error)
}
