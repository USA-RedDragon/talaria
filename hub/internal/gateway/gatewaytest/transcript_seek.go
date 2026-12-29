package gatewaytest

import (
	"encoding/json"
	"slices"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/readpos"
)

const kSeek = "seek"

func (g *Gateway) seekTranscript(p map[string]any, seek any) (any, string, func()) {
	if !slices.Contains(g.caps, gateway.CapTranscriptSeek) || str(p, kOrder) != gateway.OrderLatest ||
		!onlyKeys(p, kSessionID, kProfile, kSubagentID, kOrder, kSeek) {
		return nil, errInvalidParams, nil
	}
	var q gateway.TranscriptSeek
	b, err := json.Marshal(seek)
	if err != nil || json.Unmarshal(b, &q) != nil || !validSeek(q) {
		return nil, errInvalidParams, nil
	}
	s := g.sessions[str(p, kSessionID)]
	if s == nil {
		return nil, kNotFound, nil
	}
	rows := seekRows(s, str(p, kSubagentID))
	match, at := findSeek(rows, q)
	var next *gateway.TranscriptKey
	win := []map[string]any{}
	var older, newer bool
	if at >= 0 {
		k := seekKey(rows[at])
		next = &k
		if q.Before != nil || q.After != nil {
			lo, hi := max(0, at-seekCount(q.Before)), min(len(rows), at+1+seekCount(q.After))
			win, older, newer = rows[lo:hi], lo > 0, hi < len(rows)
		}
	}
	return map[string]any{kSessionID: s.ID, kRevision: "synthetic", "matched": match, "next": next,
		kRows: win, "has_before": older, "has_after": newer, kNextCursor: nil, kReset: true}, "", nil
}

func validSeek(q gateway.TranscriptSeek) bool {
	modes := 0
	for _, ok := range []bool{len(q.Keys) > 0, q.SinceMS != nil, q.Anchor != nil} {
		if ok {
			modes++
		}
	}
	before, after := seekCount(q.Before), seekCount(q.After)
	return modes == 1 && len(q.Keys) <= hub.ReadTrailMax+1 && before >= 0 && before <= gateway.MaxTranscriptPage && after >= 0 && after <= gateway.MaxTranscriptPage
}

func seekCount(v *int) int {
	if v == nil {
		return 0
	}
	return *v
}

func seekRows(s *Session, sub string) []map[string]any {
	if sub == "" {
		return transcriptRows(s)
	}
	var rows []map[string]any
	if child := s.children[sub]; child != nil {
		for i, m := range child.rows {
			if r := childRow(m, i, false); r != nil {
				rows = append(rows, r)
			}
		}
	}
	return rows
}

func seekKey(m map[string]any) gateway.TranscriptKey {
	id := rowID(m, 0)
	return gateway.TranscriptKey{RowID: id, Hash: readpos.Hash(str(m, kRole), str(m, kText), id)}
}

func findSeek(rows []map[string]any, q gateway.TranscriptSeek) (int, int) {
	if q.Anchor != nil {
		return seekAnchor(rows, *q.Anchor)
	}
	matched, start := -1, 0
	for i, key := range q.Keys {
		if at := slices.IndexFunc(rows, func(row map[string]any) bool { return seekKey(row) == key }); at >= 0 {
			matched, start = i, at+1
			break
		}
	}
	for i := start; i < len(rows); i++ {
		r := rows[i]
		if q.SinceMS != nil {
			at, _ := r["timestamp"].(float64)
			if int64(at*1000) <= *q.SinceMS {
				continue
			}
		}
		if str(r, "row_kind") == kMessage && str(r, kRole) == kAssistant && str(r, kText) != "" {
			return matched, i
		}
	}
	return matched, -1
}

func seekAnchor(rows []map[string]any, key gateway.TranscriptKey) (int, int) {
	if len(rows) == 0 {
		return -1, -1
	}
	at := 0
	candidate := rowID(rows[at], at)
	for i, row := range rows {
		k := seekKey(row)
		if k == key {
			return 0, i
		}
		nearerLower := k.RowID <= key.RowID && (candidate > key.RowID || k.RowID > candidate)
		nearerUpper := k.RowID > key.RowID && candidate > key.RowID && k.RowID < candidate
		if nearerLower || nearerUpper {
			at, candidate = i, k.RowID
		}
	}
	return -1, at
}
