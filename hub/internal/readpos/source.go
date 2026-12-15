package readpos

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"
)

// ErrTooFar means the wanted row is further than the page budget reaches.
var ErrTooFar = errors.New("readpos: the row is beyond the page budget")

// Pager reads a transcript oldest first, one page at a time, by opaque
// cursor ("" is the first page); next is "" after the last page.
type Pager interface {
	Page(ctx context.Context, cursor string) (rows []json.RawMessage, next string, err error)
}

// pagedSource is a Source over a Pager. It remembers the cursor of each page
// it has seen by the page's first row ID, so a later read starts near its row.
type pagedSource struct {
	p        Pager
	maxPages int
	mu       sync.Mutex
	starts   map[int64]string // first row ID of a page -> its cursor
}

// NewSource returns a Source that reads at most maxPages pages per call.
func NewSource(p Pager, maxPages int) Source {
	return &pagedSource{p: p, maxPages: maxPages, starts: map[int64]string{}}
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

// startFor picks the cursor of the page that may hold row id or its successors.
func (s *pagedSource) startFor(id int64) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	best, cur := int64(0), ""
	for first, c := range s.starts {
		if first <= id && first >= best {
			best, cur = first, c
		}
	}
	return cur
}

// walk calls visit for each row from the page near id on, until visit says
// stop, the transcript ends, or the page budget runs out (ErrTooFar).
func (s *pagedSource) walk(ctx context.Context, id int64, visit func(Row) bool) error {
	cursor := s.startFor(id)
	for range s.maxPages {
		rows, next, err := s.p.Page(ctx, cursor)
		if err != nil {
			return err
		}
		for i, raw := range rows {
			row, ok := ToRow(raw)
			if !ok {
				continue
			}
			if i == 0 {
				s.mu.Lock()
				s.starts[row.ID] = cursor
				s.mu.Unlock()
			}
			if visit(row) {
				return nil
			}
		}
		if next == "" || len(rows) == 0 {
			return nil
		}
		cursor = next
	}
	return ErrTooFar
}

func (s *pagedSource) Get(ctx context.Context, id int64) (Row, bool, error) {
	var out Row
	var found bool
	err := s.walk(ctx, id, func(r Row) bool {
		if r.ID == id {
			out, found = r, true
		}
		return r.ID >= id
	})
	return out, found, err
}

func (s *pagedSource) FirstReplyAfter(ctx context.Context, id int64) (Row, bool, error) {
	var out Row
	var found bool
	err := s.walk(ctx, id, func(r Row) bool {
		if r.ID > id && r.Reply {
			out, found = r, true
		}
		return found
	})
	return out, found, err
}

func (s *pagedSource) FirstReplyAfterTime(ctx context.Context, t time.Time) (Row, bool, error) {
	var out Row
	var found bool
	err := s.walk(ctx, 0, func(r Row) bool {
		if r.Reply && r.At.After(t) {
			out, found = r, true
		}
		return found
	})
	return out, found, err
}

// DefaultMaxPages bounds the pages one verification reads: 20,000 rows.
const DefaultMaxPages = 40
