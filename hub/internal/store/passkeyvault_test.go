package store_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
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

// pairAddr is the documentation address the test devices pair from.
const pairAddr = "192.0.2.1"

// pairDevice approves a device of user under name and returns it.
func pairDevice(t *testing.T, s *store.Store, user, name string) string {
	t.Helper()
	ctx := t.Context()
	_, code, err := s.StartPairing(ctx, hub.PairingRequest{Name: name, Hostname: name, OS: "linux", Addr: pairAddr}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	d, err := s.ApprovePairing(ctx, strings.ToLower(code), user, "pc", name)
	if err != nil {
		t.Fatal(err)
	}
	return d.ID
}

func TestPasskeyVaultComputers(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := t.Context()
		now := time.Unix(1_800_000_000, 0)
		s.SetClock(func() time.Time { return now })
		laptop := pairDevice(t, s, "jacob", "Framework laptop")
		desktop := pairDevice(t, s, "jacob", "Living room desktop")
		work := pairDevice(t, s, "jacob", "Work PC")
		stranger := pairDevice(t, s, "other", "Their PC")

		// Nobody has synced yet.
		if got, err := s.PasskeyVaultComputers(ctx, "jacob"); err != nil || len(got) != 0 {
			t.Fatalf("computers before any sync = %v %v", got, err)
		}
		// A stale device synced a day ago, the laptop 12 minutes ago, and
		// the laptop again just now (one row per device, never two).
		for _, step := range []struct {
			dev string
			at  time.Duration
		}{{desktop, -24 * time.Hour}, {laptop, -12 * time.Minute}, {laptop, 0}, {work, -time.Hour}} {
			now = time.Unix(1_800_000_000, 0).Add(step.at)
			if err := s.RecordPasskeyVaultSync(ctx, "jacob", step.dev); err != nil {
				t.Fatal(err)
			}
		}
		now = time.Unix(1_800_000_000, 0)
		if err := s.RecordPasskeyVaultSync(ctx, "other", stranger); err != nil {
			t.Fatal(err)
		}
		got, err := s.PasskeyVaultComputers(ctx, "jacob")
		if err != nil {
			t.Fatal(err)
		}
		want := []store.PasskeyComputer{
			{ID: laptop, Name: "Framework laptop", SyncedAt: time.Unix(1_800_000_000, 0)},
			{ID: work, Name: "Work PC", SyncedAt: time.Unix(1_800_000_000, 0).Add(-time.Hour)},
			{ID: desktop, Name: "Living room desktop", SyncedAt: time.Unix(1_800_000_000, 0).Add(-24 * time.Hour)},
		}
		if len(got) != len(want) {
			t.Fatalf("computers = %+v, want %+v", got, want)
		}
		for i := range want {
			if got[i].ID != want[i].ID || got[i].Name != want[i].Name || !got[i].SyncedAt.Equal(want[i].SyncedAt) {
				t.Fatalf("computer %d = %+v, want %+v", i, got[i], want[i])
			}
		}
		// A device the user removed from the hub drops off the list, and a
		// rename shows at once.
		if ok, err := s.RevokeDevice(ctx, "jacob", work); err != nil || !ok {
			t.Fatalf("revoke = %v %v", ok, err)
		}
		if err := s.RenameDevice(ctx, "jacob", desktop, "Den desktop"); err != nil {
			t.Fatal(err)
		}
		got, err = s.PasskeyVaultComputers(ctx, "jacob")
		if err != nil || len(got) != 2 || got[0].ID != laptop || got[1].Name != "Den desktop" {
			t.Fatalf("computers after a revoke and rename = %+v %v", got, err)
		}
	})
}
