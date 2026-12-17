package hub

import (
	"context"
	"encoding/json"
	"time"
)

// ViewCache keeps the hub's last copy of what each backend showed: its
// chat list (key "") and the newest rows of each chat (key "s:" and the
// session ID). A page that opens while the backend restarts gets this copy
// at once, on any replica, and the fresh one when the backend answers.
type ViewCache interface {
	SaveView(ctx context.Context, backendID, key string, data []byte, at time.Time) error
	View(ctx context.Context, backendID, key string) (data []byte, at time.Time, ok bool, err error)
}

// ViewListKey is the ViewCache key of a backend's chat list.
const ViewListKey = ""

// ViewDeepKey is the ViewCache key of a backend's deep read: its chats as far
// back as Hermes goes, which finds the pinned ones the newest page lacks.
const ViewDeepKey = "deep"

// ViewOlderKey is the ViewCache key of the chats the hub looked up by id
// because the newest page lacked them (pinned chats).
const ViewOlderKey = "older"

// ViewSnapshotKey is the ViewCache key of a chat's snapshot.
func ViewSnapshotKey(sessionID string) string { return "s:" + sessionID }

type cachedKey struct{}

type resumeKey struct{}

// WithResume asks Attach to go on after c, the cursor of the last event a
// viewer got from another replica (or this one before a restart): the
// events after it, without a snapshot, when this replica's buffer still
// has them; else the snapshot as for a fresh open.
func WithResume(ctx context.Context, c Cursor) context.Context {
	return context.WithValue(ctx, resumeKey{}, c)
}

// ResumeFrom is the cursor WithResume set on ctx, zero when none.
func ResumeFrom(ctx context.Context) Cursor {
	c, _ := ctx.Value(resumeKey{}).(Cursor)
	return c
}

// WithCached lets Sessions and Attach answer with the hub's last copy when
// the backend is slow to answer, for a page that shows it until the fresh
// one comes. Without it they wait for the backend as before.
func WithCached(ctx context.Context) context.Context {
	return context.WithValue(ctx, cachedKey{}, true)
}

type parkedKey struct{}

// WithParked identifies the last event drawn by a returning viewer on this replica.
func WithParked(ctx context.Context, seq int64) context.Context {
	return context.WithValue(ctx, parkedKey{}, seq)
}

// Parked returns zero when the page has no retained transcript.
func Parked(ctx context.Context) int64 {
	seq, _ := ctx.Value(parkedKey{}).(int64)
	return seq
}

type listAfterKey struct{}

// WithListAfter asks for a chat list taken after t: the user changed
// something at t, so a list the hub kept from before it would not show it.
func WithListAfter(ctx context.Context, t time.Time) context.Context {
	return context.WithValue(ctx, listAfterKey{}, t)
}

// ListAfter is the time WithListAfter set on ctx, zero when none.
func ListAfter(ctx context.Context) time.Time {
	t, _ := ctx.Value(listAfterKey{}).(time.Time)
	return t
}

// Cached reports whether WithCached is set on ctx.
func Cached(ctx context.Context) bool {
	v, _ := ctx.Value(cachedKey{}).(bool)
	return v
}

// The newest rows of a snapshot: back from the end until HeadRows rows or
// HeadBytes bytes, then back to the user message that starts the turn.
const (
	HeadRows  = 40
	HeadBytes = 96 << 10
)

const (
	roleUser      = "user"
	roleAssistant = "assistant"
)

// HeadCut is where the newest rows of msgs start (see HeadRows): 0 when
// they are all of them.
func HeadCut(msgs []json.RawMessage) int {
	i, size := len(msgs), 0
	for i > 0 && len(msgs)-i < HeadRows && size < HeadBytes {
		i--
		size += len(msgs[i])
	}
	// A long turn (hundreds of tool calls) is cut at an assistant row, whose
	// tool calls name the tool rows after it, rather than sent whole.
	at, firstAssistant := i, -1
	for i > 0 && size < 4*HeadBytes {
		r := rowRole(msgs[i])
		if r == roleUser {
			return i
		}
		if r == roleAssistant && firstAssistant < 0 {
			firstAssistant = i
		}
		i--
		size += len(msgs[i])
	}
	if i == 0 {
		return 0
	}
	if firstAssistant >= 0 {
		return firstAssistant
	}
	return at
}

func rowRole(m json.RawMessage) string {
	var r struct {
		Role string `json:"role"`
	}
	_ = json.Unmarshal(m, &r)
	return r.Role
}
