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

// pager serves rows 1..n, size per page. Oldest order pages start at the
// first row ("p<i>" is row index i); latest order pages back from the end
// ("p<i>" is the end index of the page).
type pager struct {
	n, size int
	calls   int
	role    func(id int) string
}

func (p *pager) row(id int) json.RawMessage {
	role := "assistant"
	if p.role != nil {
		role = p.role(id)
	}
	b, _ := json.Marshal(map[string]any{"row_kind": "message", "row_id": id, "role": role, "text": "t", "timestamp": float64(id * 100)}) //nolint:errchkjson // a test row
	return b
}

func (p *pager) Page(_ context.Context, cursor string, latest bool) ([]json.RawMessage, string, error) {
	p.calls++
	var out []json.RawMessage
	if latest {
		end := p.n
		if cursor != "" {
			end, _ = strconv.Atoi(cursor[1:])
		}
		start := max(end-p.size, 0)
		for i := start; i < end; i++ {
			out = append(out, p.row(i+1))
		}
		next := ""
		if start > 0 {
			next = fmt.Sprintf("p%d", start)
		}
		return out, next, nil
	}
	start := 0
	if cursor != "" {
		start, _ = strconv.Atoi(cursor[1:])
	}
	for i := start; i < min(start+p.size, p.n); i++ {
		out = append(out, p.row(i+1))
	}
	next := ""
	if start+p.size < p.n {
		next = fmt.Sprintf("p%d", start+p.size)
	}
	return out, next, nil
}

func TestSourceGetFindsRowAcrossPages(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	r, ok, _ := readpos.NewSource(&pager{n: 10, size: 3}, 10).FirstReplyAfterTime(context.Background(), time.Unix(450, 0))
	if !ok || r.ID != 5 {
		t.Fatalf("%+v %v", r, ok)
	}
}

func TestSourceReadsAtMostMaxPages(t *testing.T) {
	t.Parallel()
	p := &pager{n: 1000, size: 10}
	_, ok, err := readpos.NewSource(p, 3).Get(context.Background(), 500)
	if ok || err == nil || p.calls != 3 {
		t.Fatalf("ok=%v err=%v calls=%d, want bounded failure after 3 pages", ok, err, p.calls)
	}
}

func TestSourceNearTailKeyCostsOnePageInAHugeChat(t *testing.T) {
	t.Parallel()
	p := &pager{n: 100000, size: 500}
	src := readpos.NewSource(p, readpos.DefaultMaxPages)
	r, ok, err := src.Get(context.Background(), 99900)
	if err != nil || !ok || r.ID != 99900 || p.calls != 1 {
		t.Fatalf("%+v %v %v calls=%d", r, ok, err, p.calls)
	}
	next, ok, err := src.FirstReplyAfter(context.Background(), 99990)
	if err != nil || !ok || next.ID != 99991 || p.calls != 1 {
		t.Fatalf("%+v %v %v calls=%d", next, ok, err, p.calls)
	}
}

func TestSourceMissingRowIsNotFoundWithoutError(t *testing.T) {
	t.Parallel()
	_, ok, err := readpos.NewSource(&pager{n: 10, size: 4}, 8).Get(context.Background(), 99)
	if ok || err != nil {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
}

func TestSourceReachesRowsBeyondTwoThousand(t *testing.T) {
	t.Parallel()
	p := &pager{n: 6000, size: 500}
	r, ok, err := readpos.NewSource(p, readpos.DefaultMaxPages).Get(context.Background(), 200)
	if err != nil || !ok || r.ID != 200 {
		t.Fatalf("%+v %v %v", r, ok, err)
	}
}
