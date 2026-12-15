package readpos_test

import (
	"context"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/readpos"
)

// fake is an in-memory transcript.
type fake struct{ rows []readpos.Row }

func (f *fake) Get(_ context.Context, id int64) (readpos.Row, bool, error) {
	for _, r := range f.rows {
		if r.ID == id {
			return r, true, nil
		}
	}
	return readpos.Row{}, false, nil
}

func (f *fake) FirstReplyAfter(_ context.Context, id int64) (readpos.Row, bool, error) {
	for _, r := range f.rows {
		if r.ID > id && r.Reply {
			return r, true, nil
		}
	}
	return readpos.Row{}, false, nil
}

func (f *fake) FirstReplyAfterTime(_ context.Context, t time.Time) (readpos.Row, bool, error) {
	for _, r := range f.rows {
		if r.At.After(t) && r.Reply {
			return r, true, nil
		}
	}
	return readpos.Row{}, false, nil
}

func rows(ids ...int64) *fake {
	f := &fake{}
	for _, id := range ids {
		f.rows = append(f.rows, readpos.Row{ID: id, Hash: readpos.Hash("assistant", "t", id), Reply: true, At: time.Unix(id*100, 0)})
	}
	return f
}

func key(id int64) hub.ReadKey {
	return hub.ReadKey{RowID: id, Hash: readpos.Hash("assistant", "t", id)}
}

func TestResolveNextIsFirstReplyAfterVerifiedKey(t *testing.T) {
	t.Parallel()
	st, err := readpos.Resolve(context.Background(), rows(1, 2, 3, 4), hub.ChatMark{ReadKey: key(2)}, time.Time{})
	if err != nil || st.State != readpos.Saved || st.Key != key(2) || st.Next.ID != 3 {
		t.Fatalf("%+v %v", st, err)
	}
}

func TestResolveCaughtUpHasNoNext(t *testing.T) {
	t.Parallel()
	st, _ := readpos.Resolve(context.Background(), rows(1, 2), hub.ChatMark{ReadKey: key(2)}, time.Time{})
	if st.State != readpos.Saved || st.Next.ID != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestResolveVanishedKeyFallsBackToLastSharedTrailKey(t *testing.T) {
	t.Parallel()
	m := hub.ChatMark{ReadKey: key(9), ReadTrail: []hub.ReadKey{key(1), key(2), key(5)}}
	// rows 5.. were rewritten: 5 now has another hash, 9 is gone, 2 survives.
	f := rows(1, 2, 3)
	f.rows = append(f.rows, readpos.Row{ID: 5, Hash: "other", Reply: true})
	st, _ := readpos.Resolve(context.Background(), f, m, time.Time{})
	if st.State != readpos.History || st.Key != key(2) || st.Next.ID != 3 {
		t.Fatalf("%+v", st)
	}
}

func TestResolveNoSharedRowResumesFromEarliestSurvivingReply(t *testing.T) {
	t.Parallel()
	m := hub.ChatMark{ReadKey: key(9), ReadTrail: []hub.ReadKey{key(8)}}
	st, _ := readpos.Resolve(context.Background(), rows(20, 21), m, time.Time{})
	if st.State != readpos.History || !st.Key.IsZero() || st.Next.ID != 20 {
		t.Fatalf("%+v", st)
	}
}

func TestResolveWithoutKeyUsesSeenTimeOnce(t *testing.T) {
	t.Parallel()
	m := hub.ChatMark{SeenAt: time.Unix(250, 0)}
	st, _ := readpos.Resolve(context.Background(), rows(1, 2, 3, 4), m, time.Time{})
	if st.State != readpos.Baseline || st.Next.ID != 3 {
		t.Fatalf("%+v", st)
	}
}

func TestResolveWithoutAnyHistoryOpensAtBottom(t *testing.T) {
	t.Parallel()
	st, _ := readpos.Resolve(context.Background(), rows(1, 2), hub.ChatMark{}, time.Time{})
	if st.State != readpos.None || st.Next.ID != 0 {
		t.Fatalf("%+v", st)
	}
}

func TestResolveUsesAccountBaselineWhenNoSeenTime(t *testing.T) {
	t.Parallel()
	st, _ := readpos.Resolve(context.Background(), rows(1, 2, 3), hub.ChatMark{}, time.Unix(150, 0))
	if st.State != readpos.Baseline || st.Next.ID != 2 {
		t.Fatalf("%+v", st)
	}
}

func TestVerifyRejectsWrongHash(t *testing.T) {
	t.Parallel()
	ok, err := readpos.Verify(context.Background(), rows(1, 2), hub.ReadKey{RowID: 2, Hash: "bad"})
	if err != nil || ok {
		t.Fatalf("%v %v", ok, err)
	}
	if ok, _ := readpos.Verify(context.Background(), rows(1, 2), key(2)); !ok {
		t.Fatal("good key rejected")
	}
}
