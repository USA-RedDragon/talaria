package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
)

// A saved list or chat copy is never dropped for age, however long ago it
// was saved and however many lists are saved after it.
func TestViewsAreNeverDroppedByAge(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := context.Background()
		old := time.UnixMilli(1_000_000_000_000)
		if err := s.SaveView(ctx, "b1", "chat:s1", []byte("rows"), old); err != nil {
			t.Fatal(err)
		}
		if err := s.SaveView(ctx, "b1", hub.ViewListKey, []byte("list"), time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, _, ok, err := s.View(ctx, "b1", "chat:s1"); err != nil || !ok {
			t.Fatalf("an old copy was dropped: %v %v", ok, err)
		}
	})
}
