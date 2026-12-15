package web

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strconv"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/readpos"
)

// historyPages bounds the pages (of readPageRows rows, newest first) one
// /history request walks back through.
const historyPages = 20

// maxHistoryRows is the most rows one /history page returns.
const maxHistoryRows = 500

func (s *Server) historyRoutes(mux *http.ServeMux) {
	mux.Handle("GET /api/sessions/{backend}/{session}/history", s.api(s.handleHistory))
}

type historyRow struct {
	id  int64
	raw json.RawMessage
	row readpos.Row
}

type historyJSON struct {
	Rows      []json.RawMessage `json:"rows"`
	HasBefore bool              `json:"has_before"`
	HasAfter  bool              `json:"has_after"`
	Key       string            `json:"key"`
	Found     bool              `json:"found"`
}

// walkBack reads the transcript newest page first until stop says the rows
// read so far reach far enough back (or the transcript or the budget ends)
// and returns the rows read, oldest first, and whether older rows exist.
func (s *Server) walkBack(ctx context.Context, p hub.RowPager, t readTarget, stop func(all []historyRow) bool) ([]historyRow, bool, error) {
	var all []historyRow
	cursor := ""
	more := true
	for range historyPages {
		rows, next, err := p.TranscriptPage(ctx, t.user, t.backend, t.session, t.sub, cursor, gateway.OrderLatest, readPageRows)
		if err != nil {
			return nil, false, err
		}
		page := make([]historyRow, 0, len(rows))
		for _, raw := range rows {
			if r, ok := readpos.ToRow(raw); ok {
				page = append(page, historyRow{id: r.ID, raw: raw, row: r})
			}
		}
		all = append(page, all...)
		cursor = next
		if next == "" {
			more = false
			break
		}
		if stop(all) {
			break
		}
	}
	return all, more, nil
}

// withKey adds the row's key to its JSON.
func withKey(h historyRow) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(h.raw, &m) != nil {
		return h.raw
	}
	k, _ := json.Marshal(formatKey(hub.ReadKey{RowID: h.id, Hash: h.row.Hash}))
	m["key"] = k
	b, err := json.Marshal(m)
	if err != nil {
		return h.raw
	}
	return b
}

func intParam(r *http.Request, name string, def int) int {
	n, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil || n < 0 {
		return def
	}
	return min(n, maxHistoryRows)
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	if !s.allowedHere(w, r) {
		return
	}
	pager, ok := s.svc.(hub.RowPager)
	if !ok {
		errorJSON(w, http.StatusNotFound, "the hub cannot read rows")
		return
	}
	q := r.URL.Query()
	mode, raw := "", ""
	for _, m := range []string{"around", "before", "after"} {
		if v := q.Get(m); v != "" {
			mode, raw = m, v
			break
		}
	}
	key, ok := parseKey(raw)
	if mode == "" || !ok {
		errorJSON(w, http.StatusBadRequest, "send around, before or after with a row key")
		return
	}
	t := s.readTargetOf(r)
	var wantBefore, wantAfter int
	switch mode {
	case "around":
		wantBefore, wantAfter = intParam(r, "before", 30), intParam(r, "after", 30)
	case "before":
		wantBefore = max(intParam(r, "limit", 30), 1)
	case "after":
		wantAfter = max(intParam(r, "limit", 30), 1)
	}
	// Walk back until the page reaches wantBefore rows older than the key.
	all, more, err := s.walkBack(r.Context(), pager, t, func(all []historyRow) bool { return olderThan(all, key.RowID) >= wantBefore+1 })
	if err != nil {
		s.fail(w, err)
		return
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].id < all[j].id })
	// at is the anchor's place: the key's row when it survives, else the last
	// row before it (the last shared row), else the first row.
	at, found := -1, false
	for i, h := range all {
		if h.id == key.RowID && h.row.Hash == key.Hash {
			at, found = i, true
			break
		}
		if h.id <= key.RowID {
			at = i
		}
	}
	if at < 0 && len(all) > 0 {
		at = 0
	}
	out := historyJSON{Rows: []json.RawMessage{}, Found: found}
	if at < 0 {
		writeJSON(w, http.StatusOK, out)
		return
	}
	out.Key = formatKey(hub.ReadKey{RowID: all[at].id, Hash: all[at].row.Hash})
	lo, hi := at, at+1 // [lo, hi)
	switch mode {
	case "around":
		lo, hi = max(at-wantBefore, 0), min(at+1+wantAfter, len(all))
	case "before":
		lo, hi = max(at-wantBefore, 0), at
		if !found {
			hi = at + 1
		}
	case "after":
		lo, hi = at+1, min(at+1+wantAfter, len(all))
	}
	for _, h := range all[lo:hi] {
		out.Rows = append(out.Rows, withKey(h))
	}
	out.HasBefore = lo > 0 || more
	out.HasAfter = hi < len(all)
	writeJSON(w, http.StatusOK, out)
}

// olderThan counts the rows with an ID below id.
func olderThan(all []historyRow, id int64) int {
	n := 0
	for _, h := range all {
		if h.id < id {
			n++
		}
	}
	return n
}
