package store_test

import (
	"errors"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/store"
)

func TestPasskeyVault(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := t.Context()
		// No vault yet: version 0 and no blob.
		if v, blob, err := s.PasskeyVault(ctx, "jacob"); err != nil || v != 0 || blob != "" {
			t.Fatalf("empty vault = %d %q %v", v, blob, err)
		}
		// The first write claims version 1.
		if err := s.PutPasskeyVault(ctx, "jacob", 0, "blob-1"); err != nil {
			t.Fatal(err)
		}
		if v, blob, err := s.PasskeyVault(ctx, "jacob"); err != nil || v != 1 || blob != "blob-1" {
			t.Fatalf("vault = %d %q %v", v, blob, err)
		}
		// A stale version is refused; the vault did not change.
		if err := s.PutPasskeyVault(ctx, "jacob", 0, "blob-2"); !errors.Is(err, store.ErrVaultConflict) {
			t.Fatalf("stale put = %v", err)
		}
		if v, blob, err := s.PasskeyVault(ctx, "jacob"); err != nil || v != 1 || blob != "blob-1" {
			t.Fatalf("vault after a stale put = %d %q %v", v, blob, err)
		}
		// The right version goes through; another user is untouched.
		if err := s.PutPasskeyVault(ctx, "jacob", 1, "blob-3"); err != nil {
			t.Fatal(err)
		}
		if v, blob, err := s.PasskeyVault(ctx, "jacob"); err != nil || v != 2 || blob != "blob-3" {
			t.Fatalf("vault = %d %q %v", v, blob, err)
		}
		if v, blob, err := s.PasskeyVault(ctx, "other"); err != nil || v != 0 || blob != "" {
			t.Fatalf("other user's vault = %d %q %v", v, blob, err)
		}
		// Two writers never overwrite each other: the loser gets a conflict.
		if err := s.PutPasskeyVault(ctx, "jacob", 1, "blob-a"); err == nil {
			t.Fatal("a second writer with the same version won")
		} else if !errors.Is(err, store.ErrVaultConflict) {
			t.Fatalf("second writer = %v", err)
		}
	})
}
