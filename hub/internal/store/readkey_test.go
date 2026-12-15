package store_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
)

const (
	hashTen = "h10"
	hashOld = "old"
)

func TestAdvanceReadIsForwardOnly(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := context.Background()
		ref := hub.SessionRef{BackendID: backendB, SessionID: chatOne}
		get := func(user string) hub.ChatMark {
			t.Helper()
			marks, _, err := s.ChatMarks(ctx, user)
			if err != nil {
				t.Fatal(err)
			}
			return marks[ref]
		}
		if m := get(userCarol); !m.ReadKey.IsZero() {
			t.Fatalf("key before any read = %+v", m.ReadKey)
		}
		ok, err := s.AdvanceRead(ctx, userCarol, backendB, chatOne, hub.ReadKey{RowID: 10, Hash: hashTen}, false)
		if err != nil || !ok {
			t.Fatalf("first advance = %v %v", ok, err)
		}
		ok, err = s.AdvanceRead(ctx, userCarol, backendB, chatOne, hub.ReadKey{RowID: 4, Hash: "h4"}, false)
		if err != nil || ok {
			t.Fatalf("backward advance = %v %v, want rejected", ok, err)
		}
		if m := get(userCarol); m.ReadKey != (hub.ReadKey{RowID: 10, Hash: hashTen}) {
			t.Fatalf("key after backward write = %+v", m.ReadKey)
		}
		ok, _ = s.AdvanceRead(ctx, userCarol, backendB, chatOne, hub.ReadKey{RowID: 10, Hash: hashTen}, false)
		if ok {
			t.Fatal("same key reported as moved")
		}
		if ok, _ = s.AdvanceRead(ctx, userCarol, backendB, chatOne, hub.ReadKey{RowID: 25, Hash: "h25"}, false); !ok {
			t.Fatal("forward advance rejected")
		}
		m := get(userCarol)
		if m.ReadKey.RowID != 25 || len(m.ReadTrail) == 0 || m.ReadTrail[len(m.ReadTrail)-1].RowID != 10 {
			t.Fatalf("mark = %+v, want key 25 with 10 in the trail", m)
		}
		if other := get("dave"); !other.ReadKey.IsZero() {
			t.Fatalf("another user's key = %+v", other.ReadKey)
		}
	})
}

func TestReadTrailKeepsRecentKeysOnly(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := context.Background()
		for i := int64(1); i <= 30; i++ {
			if _, err := s.AdvanceRead(ctx, userCarol, backendB, chatOne, hub.ReadKey{RowID: i, Hash: "h"}, false); err != nil {
				t.Fatal(err)
			}
		}
		marks, _, _ := s.ChatMarks(ctx, userCarol)
		m := marks[hub.SessionRef{BackendID: backendB, SessionID: chatOne}]
		if len(m.ReadTrail) != hub.ReadTrailMax || m.ReadTrail[len(m.ReadTrail)-1].RowID != 29 {
			t.Fatalf("trail = %+v", m.ReadTrail)
		}
	})
}

func TestManualUnreadKeepsKeyAndReadClearsIt(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := context.Background()
		ref := hub.SessionRef{BackendID: backendB, SessionID: chatOne}
		_, _ = s.AdvanceRead(ctx, userCarol, backendB, chatOne, hub.ReadKey{RowID: 7, Hash: "h7"}, false)
		if err := s.MarkUnread(ctx, userCarol, backendB, chatOne); err != nil {
			t.Fatal(err)
		}
		marks, _, _ := s.ChatMarks(ctx, userCarol)
		if m := marks[ref]; !m.Unread || m.ReadKey.RowID != 7 {
			t.Fatalf("after mark unread = %+v", m)
		}
		if _, err := s.AdvanceRead(ctx, userCarol, backendB, chatOne, hub.ReadKey{RowID: 9, Hash: "h9"}, false); err != nil {
			t.Fatal(err)
		}
		marks, _, _ = s.ChatMarks(ctx, userCarol)
		if m := marks[ref]; !m.Unread || m.ReadKey.RowID != 9 {
			t.Fatalf("a scroll advance must not clear the reminder: %+v", m)
		}
		if err := s.MarkRead(ctx, userCarol, backendB, chatOne, time.Now()); err != nil {
			t.Fatal(err)
		}
		marks, _, _ = s.ChatMarks(ctx, userCarol)
		if m := marks[ref]; m.Unread || m.ReadKey.RowID != 9 {
			t.Fatalf("after mark read = %+v", m)
		}
	})
}

func TestAdvanceReadCaughtUpClearsUnreadAndPartialSetsIt(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := context.Background()
		now := time.UnixMilli(1_700_000_000_000)
		s.SetClock(func() time.Time { return now })
		ref := hub.SessionRef{BackendID: backendB, SessionID: chatOne}
		if _, err := s.AdvanceRead(ctx, userCarol, backendB, chatOne, hub.ReadKey{RowID: 3, Hash: "h"}, false); err != nil {
			t.Fatal(err)
		}
		marks, _, _ := s.ChatMarks(ctx, userCarol)
		if m := marks[ref]; !m.Unread {
			t.Fatalf("partial read must leave the chat unread: %+v", m)
		}
		if _, err := s.AdvanceRead(ctx, userCarol, backendB, chatOne, hub.ReadKey{RowID: 9, Hash: "h"}, true); err != nil {
			t.Fatal(err)
		}
		marks, _, _ = s.ChatMarks(ctx, userCarol)
		if m := marks[ref]; m.Unread || !m.SeenAt.Equal(now) || m.ReadKey.RowID != 9 {
			t.Fatalf("caught up = %+v", m)
		}
	})
}

func TestAdvanceReadConcurrentWritersNeverRegress(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := context.Background()
		var wg sync.WaitGroup
		for i := int64(1); i <= 40; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = s.AdvanceRead(ctx, userCarol, backendB, chatOne, hub.ReadKey{RowID: i, Hash: "h"}, false)
			}()
		}
		wg.Wait()
		marks, _, _ := s.ChatMarks(ctx, userCarol)
		if got := marks[hub.SessionRef{BackendID: backendB, SessionID: chatOne}].ReadKey.RowID; got != 40 {
			t.Fatalf("key = %d, want 40", got)
		}
	})
}

func TestReplaceReadKeyMovesBackForRewrittenHistory(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := context.Background()
		_, _ = s.AdvanceRead(ctx, userCarol, backendB, chatOne, hub.ReadKey{RowID: 50, Hash: hashOld}, false)
		if err := s.ReplaceReadKey(ctx, userCarol, backendB, chatOne, hub.ReadKey{RowID: 40, Hash: "shared"}, hub.ReadKey{RowID: 50, Hash: hashOld}); err != nil {
			t.Fatal(err)
		}
		marks, _, _ := s.ChatMarks(ctx, userCarol)
		if m := marks[hub.SessionRef{BackendID: backendB, SessionID: chatOne}]; m.ReadKey.RowID != 40 {
			t.Fatalf("key = %+v", m.ReadKey)
		}
		// A late write that expected the old key must lose.
		err := s.ReplaceReadKey(ctx, userCarol, backendB, chatOne, hub.ReadKey{RowID: 3, Hash: "x"}, hub.ReadKey{RowID: 50, Hash: hashOld})
		if err == nil {
			t.Fatal("replace with a stale expected key succeeded")
		}
	})
}
