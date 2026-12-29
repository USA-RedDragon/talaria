package web

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

const maxReadWindowBytes = 4 << 20

type openingRows struct {
	before, after int
	ahead         int
	edge          []historyRow
	next          string
	anchors       []readWindowAnchor
	direct        *historyJSON
}

type readWindowAnchor struct {
	id     int64
	at     time.Time
	window readWindow
}

func (a *readWindowAnchor) matches(h historyRow) bool {
	if !h.row.Reply {
		return false
	}
	if !a.at.IsZero() {
		return h.row.At.After(a.at)
	}
	return h.id > a.id
}

type readWindow struct {
	key          hub.ReadKey
	rows         []historyRow
	before       int
	older, newer bool
}

func (o *openingRows) seed(m hub.ChatMark, base time.Time) {
	if !m.ReadKey.IsZero() {
		o.anchors = append(o.anchors, readWindowAnchor{id: m.ReadKey.RowID})
		for i := len(m.ReadTrail) - 1; i >= 0; i-- {
			o.anchors = append(o.anchors, readWindowAnchor{id: m.ReadTrail[i].RowID})
		}
		o.anchors = append(o.anchors, readWindowAnchor{})
		return
	}
	at := m.SeenAt
	if at.IsZero() {
		at = base
	}
	if !at.IsZero() {
		o.anchors = append(o.anchors, readWindowAnchor{at: at})
	}
}

func (o *openingRows) add(raws []json.RawMessage, next string) {
	page := historyRows(raws)
	for i := range o.anchors {
		a := &o.anchors[i]
		if at := slices.IndexFunc(page, a.matches); at >= 0 {
			a.window = o.capture(page, at)
		} else {
			a.window.prepend(page, o.before)
		}
	}
	o.next = next
	if len(raws) == 0 {
		o.next = ""
	}
	o.ahead += len(page)
	oldEdge := o.edge
	o.edge = slices.Clone(page[:min(len(page), o.after)])
	o.edge = append(o.edge, oldEdge[:min(len(oldEdge), o.after-len(o.edge))]...)
	o.trim()
}

func (o *openingRows) capture(page []historyRow, at int) readWindow {
	lo, hi := max(at-o.before, 0), min(at+1+o.after, len(page))
	extra := min(at+1+o.after-hi, o.ahead)
	if extra > len(o.edge) {
		return readWindow{}
	}
	w := readWindow{
		key:    hub.ReadKey{RowID: page[at].id, Hash: page[at].row.Hash},
		rows:   append(slices.Clone(page[lo:hi]), o.edge[:extra]...),
		before: at - lo,
		older:  lo > 0,
		newer:  at+1+o.after < len(page)+o.ahead,
	}
	return w
}

func (w *readWindow) prepend(page []historyRow, before int) {
	if len(w.rows) == 0 {
		return
	}
	n := min(before-w.before, len(page))
	if n > 0 {
		w.rows = append(slices.Clone(page[len(page)-n:]), w.rows...)
		w.before += n
	}
	w.older = w.older || len(page) > n
}

func rowBytes(rows []historyRow) int {
	n := 0
	for _, r := range rows {
		n += len(r.raw)
	}
	return n
}

func (o *openingRows) trim() {
	left := maxReadWindowBytes
	for i := range o.anchors {
		w := &o.anchors[i].window
		if n := rowBytes(w.rows); n <= left {
			left -= n
		} else {
			*w = readWindow{}
		}
	}
	for i, r := range o.edge {
		if len(r.raw) > left {
			clear(o.edge[i:])
			o.edge = o.edge[:i]
			break
		}
		left -= len(r.raw)
	}
}

func (o *openingRows) window(ctx context.Context, p *pageSource, st readState) *historyJSON {
	if o.direct != nil {
		return o.direct
	}
	if st.NextRowID == 0 {
		return nil
	}
	key := hub.ReadKey{RowID: st.NextRowID, Hash: st.NextHash}
	for _, a := range o.anchors {
		if w := a.window; w.key == key {
			return o.finish(ctx, p, w)
		}
	}
	return nil
}

func (o *openingRows) finish(ctx context.Context, p *pageSource, w readWindow) *historyJSON {
	more := o.next != ""
	if more && w.before < o.before {
		pager := *p
		pager.opening = nil
		rows, next, err := pager.Page(ctx, o.next, true)
		if err != nil {
			return nil
		}
		more = next != "" && len(rows) > 0
		w.prepend(historyRows(rows), o.before)
		if (more && w.before < o.before) || rowBytes(w.rows) > maxReadWindowBytes {
			return nil
		}
	}
	h := historyWindow(w.rows, w.older || more, w.key, anchorAround, o.before, o.after)
	h.HasAfter = h.HasAfter || w.newer
	if !h.Found {
		return nil
	}
	return &h
}
