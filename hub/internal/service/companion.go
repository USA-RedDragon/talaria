package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// noCompanion says whether err is a gateway that has no such Companion method.
func noCompanion(err error) bool {
	var rerr *gateway.RPCError
	if !errors.As(err, &rerr) {
		return false
	}
	return rerr.Code == gateway.CodeMethodNotFound || strings.Contains(rerr.Message, "unknown method") || rerr.Message == "method_not_found"
}

// CompanionCall runs one companion.* method on backendID, or on the first
// backend of user's that has a Companion.
func (s *Service) CompanionCall(ctx context.Context, user, backendID, method string, params map[string]any) (string, json.RawMessage, error) {
	ids := []string{backendID}
	if backendID == "" {
		ids = ids[:0]
		for _, id := range s.order {
			if _, err := s.backend(ctx, user, id); err == nil {
				ids = append(ids, id)
			}
		}
	}
	var last error
	for _, id := range ids {
		b, err := s.backend(ctx, user, id)
		if err != nil {
			return "", nil, err
		}
		c, err := b.conn(ctx)
		if err != nil {
			last = err
			continue
		}
		cctx, cancel := b.timeout(ctx)
		var raw json.RawMessage
		err = c.Call(cctx, method, params, &raw)
		cancel()
		switch {
		case err == nil:
			return id, raw, nil
		case noCompanion(err):
			continue
		}
		return "", nil, refusal(err)
	}
	if last != nil {
		return "", nil, last
	}
	return "", nil, hub.ErrNoCompanion
}
