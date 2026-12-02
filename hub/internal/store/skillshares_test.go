package store_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/store"
)

const (
	nameInvoice = "invoice-check"
	zipS        = "s.zip"
	nameMore    = "one-more"
)

func TestSkillShares(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := context.Background()
		now := time.UnixMilli(1_700_000_000_000)
		s.SetClock(func() time.Time { return now })
		bundle := []byte("PK\x00\x01zip bytes")
		id, err := s.AddSkillShare(ctx, store.SkillShare{From: userAlice, To: userBob, Name: nameInvoice, Description: "Check invoices",
			Note: "try this", Filename: "invoice-check.zip", Bundle: bundle})
		if err != nil || id == "" {
			t.Fatalf("add = %q %v", id, err)
		}
		now = now.Add(time.Minute)
		id2, err := s.AddSkillShare(ctx, store.SkillShare{From: userAlice, To: userBob, Name: "other", Filename: "other.zip", Bundle: []byte("x")})
		if err != nil || id2 == id {
			t.Fatalf("second add = %q %v", id2, err)
		}
		list, err := s.SkillShares(ctx, userBob)
		if err != nil || len(list) != 2 || list[0].ID != id2 || list[1].ID != id {
			t.Fatalf("bob's list = %+v %v", list, err)
		}
		got := list[1]
		if got.From != userAlice || got.To != userBob || got.Name != nameInvoice || got.Note != "try this" || got.Description != "Check invoices" ||
			got.Filename != "invoice-check.zip" || !bytes.Equal(got.Bundle, bundle) || !got.CreatedAt.Equal(time.UnixMilli(1_700_000_000_000)) {
			t.Fatalf("share = %+v", got)
		}
		if l, err := s.SkillShares(ctx, userAlice); err != nil || len(l) != 0 || l == nil {
			t.Fatalf("the sender's incoming list = %+v %v", l, err)
		}
		if _, ok, err := s.SkillShare(ctx, id, userAlice); ok || err != nil {
			t.Fatalf("the sender reads the share as recipient: %v %v", ok, err)
		}
		if sh, ok, err := s.SkillShare(ctx, id, userBob); !ok || err != nil || sh.Name != nameInvoice {
			t.Fatalf("recipient read = %+v %v %v", sh, ok, err)
		}
		if ok, err := s.DeleteSkillShare(ctx, id, userAlice); ok || err != nil {
			t.Fatalf("a non-recipient deleted it: %v %v", ok, err)
		}
		if ok, err := s.DeleteSkillShare(ctx, id, userBob); !ok || err != nil {
			t.Fatalf("recipient delete = %v %v", ok, err)
		}
		if ok, _ := s.DeleteSkillShare(ctx, id, userBob); ok {
			t.Fatal("deleted twice")
		}
	})
}

func TestSkillSharesLimit(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := context.Background()
		for i := range store.MaxPendingSkillShares {
			if _, err := s.AddSkillShare(ctx, store.SkillShare{From: userAlice, To: userBob, Name: fmt.Sprintf("s%d", i), Filename: zipS, Bundle: []byte("x")}); err != nil {
				t.Fatalf("add %d = %v", i, err)
			}
		}
		if _, err := s.AddSkillShare(ctx, store.SkillShare{From: userAlice, To: userBob, Name: nameMore, Filename: zipS, Bundle: []byte("x")}); !errors.Is(err, store.ErrTooManySkillShares) {
			t.Fatalf("over the limit = %v", err)
		}
		// Another recipient has a limit of their own.
		if _, err := s.AddSkillShare(ctx, store.SkillShare{From: userAlice, To: userCarol, Name: "ok", Filename: zipS, Bundle: []byte("x")}); err != nil {
			t.Fatalf("carol = %v", err)
		}
	})
}

func TestDeleteAccountDeletesItsSkillShares(t *testing.T) {
	t.Parallel()
	backends(t, func(t *testing.T, s *store.Store) {
		ctx := context.Background()
		for _, n := range []string{userAlice, userBob, userCarol} {
			if err := s.CreateAccount(ctx, store.Account{Name: n}); err != nil {
				t.Fatal(err)
			}
		}
		add := func(from, to string) string {
			id, err := s.AddSkillShare(ctx, store.SkillShare{From: from, To: to, Name: "n", Filename: "n.zip", Bundle: []byte("x")})
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
		sent, received, other := add(userBob, userCarol), add(userCarol, userBob), add(userAlice, userCarol)
		if err := s.DeleteAccount(ctx, userBob); err != nil {
			t.Fatal(err)
		}
		list, err := s.SkillShares(ctx, userCarol)
		if err != nil || len(list) != 1 || list[0].ID != other {
			t.Fatalf("carol's shares after bob left = %+v %v (sent %s received %s)", list, err, sent, received)
		}
		if l, _ := s.SkillShares(ctx, userBob); len(l) != 0 {
			t.Fatalf("bob's shares = %+v", l)
		}
	})
}
