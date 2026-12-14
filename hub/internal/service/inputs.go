package service

import (
	"context"
	"sort"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

var _ hub.PendingInputs = (*Service)(nil)

// PendingInputs lists the inputs of the session's latest pending list. See
// hub.PendingInputs.
func (s *Service) PendingInputs(ctx context.Context, user, backendID, sessionID string) ([]hub.PendingInput, error) {
	var held []gateway.PendingAdmission
	err := s.withSession(ctx, user, backendID, sessionID, func(_ *backend, ls *live) error {
		ls.mu.Lock()
		defer ls.mu.Unlock()
		for _, p := range ls.inputs {
			held = append(held, p)
		}
		return nil
	})
	// In the order Hermes admitted them: the admission ID is random, so sorting by it
	// listed queued messages in an order the user never sent them.
	sort.Slice(held, func(i, j int) bool {
		if held[i].Sequence != held[j].Sequence {
			return held[i].Sequence < held[j].Sequence
		}
		return held[i].AdmissionID < held[j].AdmissionID
	})
	out := make([]hub.PendingInput, 0, len(held))
	for _, p := range held {
		out = append(out, hub.PendingInput{ID: p.AdmissionID, SubmissionID: p.InputID, Status: p.Status})
	}
	return out, err
}
