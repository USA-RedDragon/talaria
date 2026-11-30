package service

import (
	"context"
	"sort"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

var _ hub.PendingInputs = (*Service)(nil)

// PendingInputs lists the inputs of the session's latest pending list. See
// hub.PendingInputs.
func (s *Service) PendingInputs(ctx context.Context, user, backendID, sessionID string) ([]hub.PendingInput, error) {
	out := []hub.PendingInput{}
	err := s.withSession(ctx, user, backendID, sessionID, func(_ *backend, ls *live) error {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		for _, p := range ls.inputs {
			out = append(out, hub.PendingInput{ID: p.AdmissionID, SubmissionID: p.InputID, Status: p.Status})
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, err
}
