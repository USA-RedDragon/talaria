package web

import (
	"context"
	"strings"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

type passkeyBindings interface {
	PasskeyBindings(ctx context.Context, user, deviceID string) (string, []string, error)
}

type passkeyJobs interface {
	PasskeyJobs(ctx context.Context, user, backendID, deviceID string) ([]passkeygrant.Target, error)
}

func (s *Server) passkeyTargets(ctx context.Context, user, deviceID string) ([]passkeygrant.Target, error) {
	computers, ok := s.computers.(passkeyBindings)
	if !ok {
		return nil, hub.ErrUnknownDevice
	}
	backend, ids, err := computers.PasskeyBindings(ctx, user, deviceID)
	if err != nil {
		return nil, err
	}
	var out []passkeygrant.Target
	if jobs, ok := s.scheduled.(passkeyJobs); ok {
		out, err = jobs.PasskeyJobs(ctx, user, backend, deviceID)
		if err != nil {
			return nil, err
		}
	}
	if len(ids) == 0 {
		return out, nil
	}
	finder, ok := s.svc.(hub.SessionFinder)
	if !ok {
		return nil, hub.ErrPasskeyTargetsUnavailable
	}
	refs := make([]hub.SessionRef, len(ids))
	for i, id := range ids {
		refs[i] = hub.SessionRef{BackendID: backend, SessionID: id}
	}
	chats, err := finder.FindSessions(ctx, user, refs)
	if err != nil {
		return nil, err
	}
	return appendBoundChats(out, chats, ids, backend), nil
}

func appendBoundChats(out []passkeygrant.Target, chats []hub.Session, ids []string, backend string) []passkeygrant.Target {
	bound := make(map[string]bool, len(ids))
	for _, id := range ids {
		bound[id] = id != ""
	}
	for _, chat := range chats {
		if chat.BackendID != backend || !bound[chat.ID] || chat.Archived || chat.CronJob != "" || chat.Source == "cron" || chat.Source == "subagent" {
			continue
		}
		if title := strings.TrimSpace(chat.Title); title != "" {
			out = append(out, passkeygrant.Target{Kind: passkeygrant.TargetChat, ID: chat.ID, Name: title})
			delete(bound, chat.ID)
		}
	}
	return out
}
