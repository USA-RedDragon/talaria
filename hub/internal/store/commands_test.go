package store_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
)

// The command queue keeps a chat's commands in the order they were sent, a
// repeated ID once, and gives each to exactly one taker.
func TestCommandQueue(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := context.Background()
		now := time.UnixMilli(1_700_000_000_000)
		for i, id := range []string{"b", "a"} {
			ok, err := s.AddCommand(ctx, backendB, chatOne, hub.QueuedCommand{ID: id, Text: "/compress " + id, At: now.Add(time.Duration(i) * time.Second)})
			if err != nil || !ok {
				t.Fatalf("add %s = %v %v", id, ok, err)
			}
		}
		if ok, err := s.AddCommand(ctx, backendB, chatOne, hub.QueuedCommand{ID: "a", Text: "/compress again", At: now}); err != nil || ok {
			t.Fatalf("a repeated id = %v %v", ok, err)
		}
		if _, err := s.AddCommand(ctx, backendB, "other", hub.QueuedCommand{ID: "x", Text: "/compress", At: now}); err != nil {
			t.Fatal(err)
		}
		list, err := s.Commands(ctx, backendB, chatOne)
		if err != nil || len(list) != 2 || list[0].ID != "b" || list[1].ID != "a" || list[1].Text != "/compress a" || !list[0].At.Equal(now) {
			t.Fatalf("list = %+v %v", list, err)
		}
		chats, err := s.CommandChats(ctx)
		if err != nil || len(chats) != 2 {
			t.Fatalf("chats = %+v %v", chats, err)
		}
		c, ok, err := s.TakeCommand(ctx, backendB, chatOne, "a")
		if err != nil || !ok || c.ID != "a" {
			t.Fatalf("take a = %+v %v %v", c, ok, err)
		}
		if _, ok, _ := s.TakeCommand(ctx, backendB, chatOne, "a"); ok {
			t.Fatal("a taken twice")
		}
		// Many takers of the oldest: one wins.
		var wg sync.WaitGroup
		var mu sync.Mutex
		won := 0
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, ok, err := s.TakeCommand(ctx, backendB, chatOne, ""); err == nil && ok {
					mu.Lock()
					won++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if won != 1 {
			t.Fatalf("%d takers got the last command, want 1", won)
		}
		if list, _ := s.Commands(ctx, backendB, chatOne); len(list) != 0 {
			t.Fatalf("left %+v", list)
		}
	})
}
