package cmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/auth"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/store/storetest"
)

const (
	oldPassword = "the old password"
	nameTucker  = "tucker"
)

// stores runs fn on an SQLite store and, when HUB_TEST_POSTGRES_DSN is set,
// a PostgreSQL one. Each has tucker (locked, with an email), alice and two
// accounts that share an email.
func stores(t *testing.T, fn func(t *testing.T, st *store.Store)) {
	t.Helper()
	seed := func(t *testing.T, st *store.Store) {
		ctx := context.Background()
		hash, err := auth.NewHasher(auth.DefaultParams(), 1).Hash(ctx, oldPassword)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range []store.Account{
			{Name: nameTucker, Email: "Tucker@Example.test", PasswordHash: hash, Admin: true},
			{Name: "alice", Email: "alice@example.test", PasswordHash: hash},
			{Name: "twin1", Email: "twin@example.test", PasswordHash: hash},
			{Name: "twin2", Email: "TWIN@example.test", PasswordHash: hash},
		} {
			if err := st.CreateAccount(ctx, a); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := st.LoginFailed(ctx, nameTucker, 1, time.Hour); err != nil {
			t.Fatal(err)
		}
	}
	t.Run("sqlite", func(t *testing.T) {
		t.Parallel()
		st, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "hub.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		seed(t, st)
		fn(t, st)
	})
	t.Run("postgres", func(t *testing.T) {
		t.Parallel()
		st, err := store.OpenPostgres(context.Background(), storetest.Postgres(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		seed(t, st)
		fn(t, st)
	})
}

func pw(s string) func() (string, error) { return func() (string, error) { return s, nil } }

func TestResetPasswordByNameAndEmail(t *testing.T) {
	t.Parallel()
	for _, who := range []string{nameTucker, "TUCKER", " Tucker ", "tucker@example.test", "TUCKER@EXAMPLE.TEST"} {
		t.Run(who, func(t *testing.T) {
			t.Parallel()
			stores(t, func(t *testing.T, st *store.Store) {
				ctx := context.Background()
				before, _, _ := st.Account(ctx, nameTucker)
				if !before.Locked(time.Now()) {
					t.Fatal("seed: not locked")
				}
				var out bytes.Buffer
				if err := resetPassword(ctx, st, resetOptions{Who: who, Password: pw("a brand new password"), Out: &out}); err != nil {
					t.Fatal(err)
				}
				after, _, _ := st.Account(ctx, nameTucker)
				if after.Locked(time.Now()) || after.Failures != 0 {
					t.Fatalf("still locked: %+v", after)
				}
				if after.Epoch != before.Epoch+1 {
					t.Fatalf("epoch %d -> %d", before.Epoch, after.Epoch)
				}
				h := auth.NewHasher(auth.DefaultParams(), 1)
				if ok, _ := h.Verify(ctx, after.PasswordHash, "a brand new password"); !ok {
					t.Fatal("new password does not verify")
				}
				if ok, _ := h.Verify(ctx, after.PasswordHash, oldPassword); ok {
					t.Fatal("old password still verifies")
				}
				if !strings.Contains(out.String(), "Log in with the name: tucker") {
					t.Fatalf("output %q", out.String())
				}
				if other, _, _ := st.Account(ctx, "alice"); other.PasswordHash == after.PasswordHash || other.Epoch != 0 {
					t.Fatal("another account changed")
				}
			})
		})
	}
}

func TestResetPasswordErrors(t *testing.T) {
	t.Parallel()
	stores(t, func(t *testing.T, st *store.Store) {
		ctx := context.Background()
		cases := []struct {
			name string
			opts resetOptions
			want error
		}{
			{"unknown", resetOptions{Who: "nobody-here", Password: pw("a brand new password")}, errNoAccount},
			{"empty", resetOptions{Who: "  ", Password: pw("a brand new password")}, errNoAccount},
			{"ambiguous", resetOptions{Who: "twin@example.test", Password: pw("a brand new password")}, errAmbiguousAccount},
			{"weak", resetOptions{Who: nameTucker, Password: pw("short")}, auth.ErrWeakPassword},
			{"same as name", resetOptions{Who: "alice", Password: pw("ALICE")}, auth.ErrWeakPassword},
			{"mismatch", resetOptions{Who: nameTucker, Password: func() (string, error) { return "", errPasswordMismatch }}, errPasswordMismatch},
		}
		for _, c := range cases {
			c.opts.Out = &bytes.Buffer{}
			err := resetPassword(ctx, st, c.opts)
			if !errors.Is(err, c.want) {
				t.Errorf("%s: err = %v, want %v", c.name, err, c.want)
			}
			if err != nil && (strings.Contains(err.Error(), "twin1") || strings.Contains(err.Error(), "twin2")) {
				t.Errorf("%s: error names accounts: %v", c.name, err)
			}
		}
		if a, _, _ := st.Account(ctx, nameTucker); !a.Locked(time.Now()) || a.Epoch != 0 {
			t.Fatalf("a failed reset changed tucker: %+v", a)
		}
	})
}

func TestResetPasswordStdin(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"a password from stdin\n": "a password from stdin", "crlf password here\r\n": "crlf password here", "no newline password": "no newline password"} {
		got, err := stdinPassword(strings.NewReader(in))()
		if err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	if _, err := stdinPassword(strings.NewReader(""))(); err == nil {
		t.Error("empty stdin was accepted")
	}
	stores(t, func(t *testing.T, st *store.Store) {
		err := resetPassword(context.Background(), st, resetOptions{Who: nameTucker, Password: stdinPassword(strings.NewReader("\n")), Out: &bytes.Buffer{}})
		if !errors.Is(err, auth.ErrWeakPassword) {
			t.Fatalf("empty line: %v", err)
		}
		if err := resetPassword(context.Background(), st, resetOptions{Who: nameTucker, Password: stdinPassword(strings.NewReader("piped in password\n")), Out: &bytes.Buffer{}}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestUnlockOnlyAndList(t *testing.T) {
	t.Parallel()
	stores(t, func(t *testing.T, st *store.Store) {
		ctx := context.Background()
		before, _, _ := st.Account(ctx, nameTucker)
		var out bytes.Buffer
		if err := resetPassword(ctx, st, resetOptions{Who: nameTucker, UnlockOnly: true, Out: &out}); err != nil {
			t.Fatal(err)
		}
		after, _, _ := st.Account(ctx, nameTucker)
		if after.Locked(time.Now()) || after.Failures != 0 || after.PasswordHash != before.PasswordHash {
			t.Fatalf("after unlock: %+v", after)
		}
		out.Reset()
		if err := resetPassword(ctx, st, resetOptions{List: true, Out: &out}); err != nil {
			t.Fatal(err)
		}
		s := out.String()
		if !strings.Contains(s, "tucker\tTucker@Example.test\tadmin=true\tlocked=false") || strings.Contains(s, "argon2") {
			t.Fatalf("list = %q", s)
		}
	})
}

// TestResetPasswordCommandNeedsNoPublicURL runs the command the way a
// container console does: no public URL and no other hub setting but the
// database path.
func TestResetPasswordCommandNeedsNoPublicURL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hub.db")
	st, err := store.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.CreateAccount(context.Background(), store.Account{Name: nameTucker, Email: "t@example.test", Admin: true}); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	t.Setenv("HUB_STORE_PATH", path)
	t.Setenv("CONFIG", "")
	t.Setenv(publicURLEnv, "")
	_ = os.Unsetenv(publicURLEnv)
	cmd := NewCommand("test", "test")
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"reset-password", "--list"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "tucker\tt@example.test\tadmin=true") {
		t.Fatalf("output %q", out.String())
	}
}
