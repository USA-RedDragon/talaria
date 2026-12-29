package service

import (
	"context"
	"errors"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
)

var errTranscriptSeekResult = errors.New("invalid transcript seek result")

func (s *Service) TranscriptSeek(ctx context.Context, user, backendID, sessionID, subagentID string, q gateway.TranscriptSeek) (gateway.TranscriptSeekResult, bool, error) {
	var result gateway.TranscriptSeekResult
	b, err := s.backend(ctx, user, backendID)
	if err != nil {
		return result, false, err
	}
	var attempted bool
	err = retryRead(ctx, func() error {
		c, err := b.conn(ctx)
		if err != nil {
			return err
		}
		supported, err := b.hasCapability(ctx, c, gateway.CapTranscriptSeek)
		attempted = supported
		if err != nil || !supported {
			return err
		}
		result = gateway.TranscriptSeekResult{}
		p := gateway.TranscriptParams{SessionID: sessionID, SubagentID: subagentID, Order: gateway.OrderLatest, Seek: &q}
		if err := c.CallRead(ctx, b.svc.opts.CallTimeout, gateway.MethodTranscript, p, &result); err != nil {
			return err
		}
		if !result.Valid(sessionID, q) {
			return errTranscriptSeekResult
		}
		return nil
	})
	return result, attempted, refusal(err)
}
