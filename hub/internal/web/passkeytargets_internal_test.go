package web

import (
	"context"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

const (
	directChat     = "active"
	scheduledOrder = "orders"
)

type computerList = hub.Computers
type targetComputers struct{ computerList }

func (targetComputers) PasskeyBindings(context.Context, string, string) (string, []string, error) {
	return "pc", []string{directChat, "scheduled", "hidden", "child"}, nil
}

type targetChats struct{ hub.Service }

func (targetChats) FindSessions(_ context.Context, user string, refs []hub.SessionRef) ([]hub.Session, error) {
	if user != "alice" || len(refs) != 4 || refs[0] != (hub.SessionRef{BackendID: "pc", SessionID: directChat}) {
		return nil, hub.ErrForbidden
	}

	return []hub.Session{
		{ID: directChat, BackendID: "another-backend", Title: "Not this computer"},
		{ID: directChat, BackendID: "pc", Title: "Trip planning"},
		{ID: "unbound", BackendID: "pc", Title: "No computer"},
		{ID: "scheduled", BackendID: "pc", Title: "Order updates", CronJob: scheduledOrder},
		{ID: "hidden", BackendID: "pc", Title: "Old chat", Archived: true},
		{ID: "child", BackendID: "pc", Title: "Helper", Source: "subagent"},
	}, nil
}

type targetJobs struct{ hub.Scheduled }

func (targetJobs) PasskeyJobs(_ context.Context, user, backendID, deviceID string) ([]passkeygrant.Target, error) {
	if user != "alice" || backendID != "pc" || deviceID != "desk" {
		return nil, hub.ErrUnknownDevice
	}
	return []passkeygrant.Target{{Kind: passkeygrant.TargetJob, ID: scheduledOrder, Name: "Order updates", Schedule: "Daily at 8 AM"}}, nil
}

func TestPasskeyTargetsOnlyBoundChatsAndJobs(t *testing.T) {
	t.Parallel()
	s := Server{svc: targetChats{}, computers: targetComputers{}, scheduled: targetJobs{}}
	targets, err := s.passkeyTargets(t.Context(), "alice", "desk")
	if err != nil || len(targets) != 2 || targets[0].ID != scheduledOrder || targets[1].Kind != passkeygrant.TargetChat || targets[1].Name != "Trip planning" {
		t.Fatal("wrong permission choices", err)
	}
}
