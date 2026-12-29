package web

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"sort"
	"strconv"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/readpos"
)

// historyPages bounds the pages (of readPageRows rows, newest first) one
// /history request walks back through.
const historyPages = maxReadPages + 1

// maxHistoryRows is the most rows one /history page returns.
const maxHistoryRows = 500

// historyDefault is how many rows a side has when the request names none.
const historyDefault = 30

// History anchors.
const (
	anchorAround  = "around"
	anchorBefore  = "before"
	anchorAfter   = "after"
	historyMarker = "anchor"
	historyFound  = "found"
)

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
func walkBack(ctx context.Context, p *pageSource, stop func(all []historyRow) bool) ([]historyRow, bool, error) {
	var all []historyRow
	cursor := ""
	more := true
	for range historyPages {
		rows, next, err := p.Page(ctx, cursor, true)
		if err != nil {
			return nil, false, err
		}
		all = append(historyRows(rows), all...)
		cursor = next
		if next == "" || len(rows) == 0 {
			more = false
			break
		}
		if stop(all) {
			break
		}
	}
	return all, more, nil
}

func historyRows(rows []json.RawMessage) []historyRow {
	page := make([]historyRow, 0, len(rows))
	for _, raw := range rows {
		if r, ok := readpos.ToRow(raw); ok {
			page = append(page, historyRow{id: r.ID, raw: raw, row: r})
		}
	}
	return page
}

// withKey adds the row's key to its JSON.
func withKey(h historyRow) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(h.raw, &m) != nil {
		return h.raw
	}
	k, err := json.Marshal(formatKey(hub.ReadKey{RowID: h.id, Hash: h.row.Hash}))
	if err != nil {
		return h.raw
	}
	m["key"] = k
	b, err := json.Marshal(m)
	if err != nil {
		return h.raw
	}
	return b
}

func intParam(r *http.Request, name string) int {
	n, err := strconv.Atoi(r.URL.Query().Get(name))
	if err != nil || n < 0 {
		return historyDefault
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
	for _, m := range []string{anchorAround, anchorBefore, anchorAfter} {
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
	case anchorAround:
		wantBefore, wantAfter = intParam(r, "before"), intParam(r, "after")
	case anchorBefore:
		wantBefore = max(intParam(r, "limit"), 1)
	case anchorAfter:
		wantAfter = max(intParam(r, "limit"), 1)
	}
	obs := readObservation{marker: historyMarker, outcome: "missing"}
	defer s.observeRead(http.MethodGet, &obs)
	anchor := gateway.TranscriptKey(key)
	seek, used, err := s.seekTranscript(r.Context(), t, gateway.TranscriptSeek{Anchor: &anchor, Before: &wantBefore, After: &wantAfter}, &obs)
	if err != nil {
		obs.outcome = readOutcomeError
		s.fail(w, err)
		return
	}
	if used {
		h := projectedHistoryWindow(seek, historyRows(seek.Rows), *seek.Matched == 0, mode, wantBefore, wantAfter)
		if h.Found {
			obs.outcome = historyFound
		}
		writeJSON(w, http.StatusOK, h)
		return
	}
	// Walk back until the page reaches wantBefore rows older than the key.
	enough := func(all []historyRow) bool { return olderThan(all, key.RowID) >= wantBefore+1 }
	all, more, err := walkBack(r.Context(), &pageSource{p: pager, t: t, obs: &obs}, enough)
	if err != nil {
		obs.outcome = readOutcomeError
		s.fail(w, err)
		return
	}
	h := historyWindow(all, more, key, mode, wantBefore, wantAfter)
	switch {
	case more && !enough(all):
		obs.outcome = "budget"
	case h.Found:
		obs.outcome = historyFound
	}
	writeJSON(w, http.StatusOK, h)
}

func historyWindow(all []historyRow, more bool, key hub.ReadKey, mode string, wantBefore, wantAfter int) historyJSON {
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
	return historyWindowAt(all, at, historyJSON{Found: found, HasBefore: more && at >= 0}, mode, wantBefore, wantAfter)
}

func projectedHistoryWindow(seek gateway.TranscriptSeekResult, rows []historyRow, found bool, mode string, before, after int) historyJSON {
	at := -1
	if seek.Next != nil {
		at = slices.IndexFunc(rows, func(h historyRow) bool {
			return h.id == seek.Next.RowID && h.row.Hash == seek.Next.Hash
		})
	}
	out := historyJSON{Found: found && at >= 0, HasBefore: seek.HasBefore, HasAfter: seek.HasAfter}
	return historyWindowAt(rows, at, out, mode, before, after)
}

func historyWindowAt(all []historyRow, at int, out historyJSON, mode string, wantBefore, wantAfter int) historyJSON {
	out.Rows = []json.RawMessage{}
	if at < 0 {
		return out
	}
	out.Key = formatKey(hub.ReadKey{RowID: all[at].id, Hash: all[at].row.Hash})
	lo, hi := at, at+1 // [lo, hi)
	switch mode {
	case anchorAround:
		lo, hi = max(at-wantBefore, 0), min(at+1+wantAfter, len(all))
	case anchorBefore:
		lo, hi = max(at-wantBefore, 0), at
		if !out.Found {
			hi = at + 1
		}
	case anchorAfter:
		lo, hi = at+1, min(at+1+wantAfter, len(all))
	}
	for _, h := range all[lo:hi] {
		out.Rows = append(out.Rows, withKey(h))
	}
	out.HasBefore = out.HasBefore || lo > 0
	out.HasAfter = out.HasAfter || hi < len(all)
	return out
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
