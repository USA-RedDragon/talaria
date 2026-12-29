package readpos

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ErrTooFar means the wanted row is further than the page budget reaches.
var ErrTooFar = errors.New("readpos: the row is beyond the page budget")

// DefaultMaxPages bounds the pages one lookup reads: 20,000 rows.
const DefaultMaxPages = 40

// Pager reads a transcript one page at a time by opaque cursor ("" starts).
// With latest the first page holds the newest rows and each next cursor names
// the page before it; otherwise it starts at the oldest. Rows within a page
// are oldest first. next is "" after the last page in that direction.
type Pager interface {
	Page(ctx context.Context, cursor string, latest bool) (rows []json.RawMessage, next string, err error)
}

// PagedSource is a Source over a Pager. A read of a row near the end of the
// chat (where a reader usually is) costs a page or two, however long the chat
// is: it pages back from the newest row and stops once it passes the row.
type PagedSource struct {
	p           Pager
	maxPages    int
	rows        []Row
	pages       int
	cursor      string
	done        bool
	newestStart int
}

// NewSource returns a single request's view of a transcript. Verification,
// trail fallback and next-reply lookup share one walk of at most maxPages
// pages. Do not share a source between requests or goroutines.
func NewSource(p Pager, maxPages int) *PagedSource {
	return &PagedSource{p: p, maxPages: maxPages}
}

type rawRow struct {
	RowID     *int64   `json:"row_id"`
	RowKind   string   `json:"row_kind"`
	Role      string   `json:"role"`
	Text      string   `json:"text"`
	Timestamp *float64 `json:"timestamp"`
}

// ToRow reads a transcript row; false when it has no row ID.
func ToRow(raw json.RawMessage) (Row, bool) {
	var r rawRow
	if json.Unmarshal(raw, &r) != nil || r.RowID == nil {
		return Row{}, false
	}
	row := Row{ID: *r.RowID, Hash: Hash(r.Role, r.Text, *r.RowID),
		Reply: r.RowKind == "message" && r.Role == "assistant" && r.Text != ""}
	if r.Timestamp != nil {
		row.At = time.UnixMilli(int64(*r.Timestamp * 1000))
	}
	return row, true
}

// back reads pages from the newest on until reached says the oldest row read
// is far enough back, or the transcript starts. It returns the rows read,
// oldest first, and fails with ErrTooFar when the budget ends before either.
func (s *PagedSource) back(ctx context.Context, reached func(oldest Row) bool) ([]Row, error) {
	for !s.done && (len(s.rows) == 0 || !reached(s.rows[0])) {
		if err := s.load(ctx); err != nil {
			return nil, err
		}
	}
	return s.rows, nil
}

func (s *PagedSource) load(ctx context.Context) error {
	if s.pages >= s.maxPages {
		return ErrTooFar
	}
	raws, next, err := s.p.Page(ctx, s.cursor, true)
	if err != nil {
		return err
	}
	page := make([]Row, 0, len(raws))
	for _, raw := range raws {
		if r, ok := ToRow(raw); ok {
			page = append(page, r)
		}
	}
	if s.pages > 0 {
		s.newestStart += len(page)
	}
	s.rows = append(page, s.rows...)
	s.pages++
	s.done = next == "" || len(raws) == 0
	s.cursor = next
	return nil
}

func (s *PagedSource) Get(ctx context.Context, id int64) (Row, bool, error) {
	rows, err := s.back(ctx, func(oldest Row) bool { return oldest.ID <= id })
	if err != nil {
		return Row{}, false, err
	}
	for _, r := range rows {
		if r.ID == id {
			return r, true, nil
		}
	}
	return Row{}, false, nil
}

func (s *PagedSource) FirstReplyAfter(ctx context.Context, id int64) (Row, bool, error) {
	rows, err := s.back(ctx, func(oldest Row) bool { return id > 0 && oldest.ID <= id })
	if err != nil {
		return Row{}, false, err
	}
	for _, r := range rows {
		if r.ID > id && r.Reply {
			return r, true, nil
		}
	}
	return Row{}, false, nil
}

func (s *PagedSource) FirstReplyAfterTime(ctx context.Context, t time.Time) (Row, bool, error) {
	rows, err := s.back(ctx, func(oldest Row) bool { return !oldest.At.IsZero() && !oldest.At.After(t) })
	if err != nil {
		return Row{}, false, err
	}
	for _, r := range rows {
		if r.Reply && r.At.After(t) {
			return r, true, nil
		}
	}
	return Row{}, false, nil
}
func (s *PagedSource) LatestReply(ctx context.Context) (Row, bool, error) {
	if s.pages == 0 {
		if err := s.load(ctx); err != nil {
			return Row{}, false, err
		}
	}
	for i := len(s.rows) - 1; i >= s.newestStart; i-- {
		if s.rows[i].Reply {
			return s.rows[i], true, nil
		}
	}
	return Row{}, false, nil
}
