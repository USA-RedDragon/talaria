package passkeygrant_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/passkeygrant"
)

func TestSelectedClaims(t *testing.T) {
	t.Parallel()
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now()
	selected := claims(now)
	selected.Scope, selected.Via = "selected", "settings"
	selected.Selection, selected.Account = "v1."+strings.Repeat("A", 43), "Fixture account"
	selected.Targets = []passkeygrant.Target{{Kind: "job", ID: "job_1", Name: "Fixture job", Schedule: "Daily"}, {Kind: "chat", ID: "chat_1", Name: "Fixture chat"}}
	token, err := passkeygrant.Sign(key, selected)
	if err != nil {
		t.Fatalf("valid selected claims: %v", err)
	}
	got, err := passkeygrant.Verify([]ed25519.PublicKey{pub}, token, now)
	if err != nil || got.Selection != selected.Selection || got.Account != selected.Account || !slices.Equal(got.Targets, selected.Targets) {
		t.Fatal("selected claims did not round-trip")
	}
	for name, change := range map[string]func(*passkeygrant.Claims){
		"empty targets":           func(c *passkeygrant.Claims) { c.Targets = nil },
		"duplicate target":        func(c *passkeygrant.Claims) { c.Targets = append(c.Targets, c.Targets[0]) },
		"unknown kind":            func(c *passkeygrant.Claims) { c.Targets[0].Kind = "helper" },
		"wildcard id":             func(c *passkeygrant.Claims) { c.Targets[0].ID = "*" },
		"unnamed target":          func(c *passkeygrant.Claims) { c.Targets[0].Name = "" },
		"legacy session":          func(c *passkeygrant.Claims) { c.SessionID = "chat_1" },
		"legacy scope":            func(c *passkeygrant.Claims) { c.Scope = passkeygrant.ScopeDevice },
		"not settings":            func(c *passkeygrant.Claims) { c.Via = "web" },
		"stale sign-in":           func(c *passkeygrant.Claims) { c.AuthTime = now.Add(-time.Hour).Unix() },
		"no sign-in":              func(c *passkeygrant.Claims) { c.AuthTime = 0 },
		"missing selection":       func(c *passkeygrant.Claims) { c.Selection = "" },
		"bad selection token":     func(c *passkeygrant.Claims) { c.Selection = "v1." + strings.Repeat("A", 42) + "=" },
		"wrong selection version": func(c *passkeygrant.Claims) { c.Selection = "v2." + strings.Repeat("A", 43) },
		"missing account":         func(c *passkeygrant.Claims) { c.Account = " " },
		"IPv4 hex spelling":       func(c *passkeygrant.Claims) { c.Origin, c.RpID = "https://127.0.0.0x1", "127.0.0.0x1" },
		"noncanonical URL":        func(c *passkeygrant.Claims) { c.Origin = testOrigin + ":0443" },
		"oversized claims":        func(c *passkeygrant.Claims) { c.Targets[0].Schedule = strings.Repeat("&", 3000) },
	} {
		c := selected
		c.Targets = slices.Clone(c.Targets)
		change(&c)
		if _, err := passkeygrant.Sign(key, c); !errors.Is(err, passkeygrant.ErrClaims) {
			t.Errorf("%s: did not reject invalid claims", name)
		}
	}
}
