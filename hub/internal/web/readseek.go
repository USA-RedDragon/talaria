package web

import (
	"context"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/readpos"
)

type transcriptSeeker interface {
	TranscriptSeek(ctx context.Context, user, backendID, sessionID, subagentID string, q gateway.TranscriptSeek) (gateway.TranscriptSeekResult, bool, error)
}

func (s *Server) seekTranscript(ctx context.Context, t readTarget, q gateway.TranscriptSeek, obs *readObservation) (gateway.TranscriptSeekResult, bool, error) {
	seeker, ok := s.svc.(transcriptSeeker)
	if !ok {
		return gateway.TranscriptSeekResult{}, false, nil
	}
	result, attempted, err := seeker.TranscriptSeek(ctx, t.user, t.backend, t.session, t.sub, q)
	if attempted && obs != nil {
		obs.pages++
	}
	return result, attempted, err
}

func readSeekQuery(m hub.ChatMark, base time.Time) gateway.TranscriptSeek {
	if !m.ReadKey.IsZero() {
		keys := []gateway.TranscriptKey{gateway.TranscriptKey(m.ReadKey)}
		for i := len(m.ReadTrail) - 1; i >= 0 && len(keys) <= hub.ReadTrailMax; i-- {
			keys = append(keys, gateway.TranscriptKey(m.ReadTrail[i]))
		}
		return gateway.TranscriptSeek{Keys: keys}
	}
	at := m.SeenAt
	if at.IsZero() {
		at = base
	}
	if at.IsZero() {
		return gateway.TranscriptSeek{}
	}
	ms := at.UnixMilli()
	return gateway.TranscriptSeek{SinceMS: &ms}
}

func (s *Server) resolveRead(ctx context.Context, t readTarget, src *readpos.PagedSource, m hub.ChatMark, base time.Time, opening *openingRows, obs *readObservation) (readpos.Position, error) {
	q := readSeekQuery(m, base)
	if len(q.Keys) == 0 && q.SinceMS == nil {
		return readpos.Position{State: readpos.None}, nil
	}
	if opening != nil {
		q.Before, q.After = &opening.before, &opening.after
	}
	r, used, err := s.seekTranscript(ctx, t, q, obs)
	if err != nil {
		return readpos.Position{}, err
	}
	if !used {
		if opening != nil {
			opening.seed(m, base)
		}
		return readpos.Resolve(ctx, src, m, base)
	}
	pos := readpos.Position{State: readpos.Baseline}
	if len(q.Keys) > 0 {
		pos.State = readpos.History
		if *r.Matched >= 0 {
			pos.Key = hub.ReadKey(q.Keys[*r.Matched])
		}
		if *r.Matched == 0 {
			pos.State = readpos.Saved
		}
	}
	if r.Next != nil {
		pos.Next = readpos.Row{ID: r.Next.RowID, Hash: r.Next.Hash}
		if opening != nil {
			opening.direct = seekOpeningWindow(r, opening.before, opening.after)
		}
	}
	return pos, nil
}

func seekOpeningWindow(r gateway.TranscriptSeekResult, before, after int) *historyJSON {
	rows := historyRows(r.Rows)
	if rowBytes(rows) > maxReadWindowBytes {
		return nil
	}
	h := projectedHistoryWindow(r, rows, true, anchorAround, before, after)
	if !h.Found {
		return nil
	}
	return &h
}
func (s *Server) verifyRead(ctx context.Context, t readTarget, src *readpos.PagedSource, key hub.ReadKey, obs *readObservation) (bool, bool, error) {
	q := gateway.TranscriptSeek{Keys: []gateway.TranscriptKey{gateway.TranscriptKey(key)}}
	r, used, err := s.seekTranscript(ctx, t, q, obs)
	if err != nil {
		return false, false, err
	}
	if used {
		return *r.Matched == 0, r.Next != nil, nil
	}
	good, err := readpos.Verify(ctx, src, key)
	if err != nil || !good {
		return false, false, err
	}
	_, more, err := src.FirstReplyAfter(ctx, key.RowID)
	return true, more, err
}
