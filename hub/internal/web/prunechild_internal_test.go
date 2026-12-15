package web

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

type childChecker struct {
	hub.Service
	live map[string]bool
}

func (c childChecker) SessionExists(_ context.Context, _, _, id string) (bool, error) {
	return c.live[id], nil
}

type recordingPruner struct {
	hub.ChatStore
	dropped []hub.SessionRef
}

func (r *recordingPruner) DeleteMarks(_ context.Context, _ string, refs []hub.SessionRef) error {
	r.dropped = append(r.dropped, refs...)
	return nil
}

// A child's read position is stored as "<session>#<subagent>", which Hermes
// has no session for: pruning must follow the parent, never drop it as gone.
func TestPruneKeepsChildReadMarksOfLiveParent(t *testing.T) {
	t.Parallel()
	rp := &recordingPruner{}
	s := &Server{chats: rp, svc: childChecker{live: map[string]bool{"p1": true}}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	child := hub.SessionRef{BackendID: "pc", SessionID: "p1#sa-1"}
	gone := hub.SessionRef{BackendID: "pc", SessionID: "p2#sa-1"}
	marks := map[hub.SessionRef]hub.ChatMark{child: {}, gone: {}}
	s.pruneMarks(context.Background(), "alice", []hub.Session{{ID: "other", BackendID: "pc"}}, marks)
	for _, r := range rp.dropped {
		if r == child {
			t.Fatalf("dropped the read mark of a live parent's child: %+v", rp.dropped)
		}
	}
	found := false
	for _, r := range rp.dropped {
		found = found || r == gone
	}
	if !found {
		t.Fatalf("child of a deleted parent not dropped: %+v", rp.dropped)
	}
}
