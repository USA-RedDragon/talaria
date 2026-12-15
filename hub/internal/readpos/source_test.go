package readpos_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/readpos"
)

// pager serves rows 1..n oldest first, pageSize per page, with cursors "p<i>".
type pager struct {
	n, size int
	calls   int
	role    func(id int) string
}

func (p *pager) Page(_ context.Context, cursor string) ([]json.RawMessage, string, error) {
	p.calls++
	start := 0
	if cursor != "" {
		start, _ = strconv.Atoi(cursor[1:])
	}
	var out []json.RawMessage
	for i := start; i < min(start+p.size, p.n); i++ {
		id := i + 1
		role := "assistant"
		if p.role != nil {
			role = p.role(id)
		}
		b, _ := json.Marshal(map[string]any{"row_kind": "message", "row_id": id, "role": role, "text": "t", "timestamp": float64(id * 100)})
		out = append(out, b)
	}
	next := ""
	if start+p.size < p.n {
		next = fmt.Sprintf("p%d", start+p.size)
	}
	return out, next, nil
}

func TestSourceGetFindsRowAcrossPages(t *testing.T) {
	src := readpos.NewSource(&pager{n: 25, size: 10}, 10)
	r, ok, err := src.Get(context.Background(), 23)
	if err != nil || !ok || r.ID != 23 || r.Hash != readpos.Hash("assistant", "t", 23) {
		t.Fatalf("%+v %v %v", r, ok, err)
	}
	if _, ok, _ := src.Get(context.Background(), 99); ok {
		t.Fatal("missing row found")
	}
}

func TestSourceFirstReplySkipsUserRows(t *testing.T) {
	p := &pager{n: 10, size: 4, role: func(id int) string {
		if id < 7 {
			return "user"
		}
		return "assistant"
	}}
	r, ok, _ := readpos.NewSource(p, 10).FirstReplyAfter(context.Background(), 2)
	if !ok || r.ID != 7 {
		t.Fatalf("%+v %v", r, ok)
	}
}

func TestSourceFirstReplyAfterTime(t *testing.T) {
	r, ok, _ := readpos.NewSource(&pager{n: 10, size: 3}, 10).FirstReplyAfterTime(context.Background(), time.Unix(450, 0))
	if !ok || r.ID != 5 {
		t.Fatalf("%+v %v", r, ok)
	}
}

func TestSourceReadsAtMostMaxPages(t *testing.T) {
	p := &pager{n: 1000, size: 10}
	_, ok, err := readpos.NewSource(p, 3).Get(context.Background(), 500)
	if ok || err == nil || p.calls != 3 {
		t.Fatalf("ok=%v err=%v calls=%d, want bounded failure after 3 pages", ok, err, p.calls)
	}
}

func TestSourceCachesPageCursors(t *testing.T) {
	p := &pager{n: 100, size: 10}
	src := readpos.NewSource(p, 20)
	_, _, _ = src.Get(context.Background(), 85)
	before := p.calls
	_, ok, _ := src.Get(context.Background(), 86)
	if !ok || p.calls-before != 1 {
		t.Fatalf("second get used %d pages", p.calls-before)
	}
}

// Hermes' oldest-order cursor is never empty: an empty page means caught up.
type endless struct{ pager }

func (e *endless) Page(ctx context.Context, cursor string) ([]json.RawMessage, string, error) {
	rows, next, err := e.pager.Page(ctx, cursor)
	if next == "" {
		next = "p" + strconv.Itoa(e.n)
	}
	return rows, next, err
}

func TestSourceEmptyPageMeansCaughtUp(t *testing.T) {
	p := &endless{pager{n: 10, size: 4}}
	_, ok, err := readpos.NewSource(p, 8).Get(context.Background(), 99)
	if ok || err != nil {
		t.Fatalf("ok=%v err=%v, want not found without error", ok, err)
	}
}

func TestSourceReachesRowsBeyondTwoThousand(t *testing.T) {
	p := &pager{n: 6000, size: 500}
	r, ok, err := readpos.NewSource(p, readpos.DefaultMaxPages).Get(context.Background(), 5800)
	if err != nil || !ok || r.ID != 5800 {
		t.Fatalf("%+v %v %v", r, ok, err)
	}
}
