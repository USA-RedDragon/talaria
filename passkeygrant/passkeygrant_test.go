package passkeygrant_test

import (
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/passkeygrant"
)

const (
	testRpID   = "login.example.com"
	testOrigin = "https://login.example.com"
	loopOrigin = "http://localhost:18731"
)

func claims(now time.Time) passkeygrant.Claims {
	return passkeygrant.Claims{Sub: "jacob", DeviceID: "d_abc", RpID: testRpID, Origin: testOrigin,
		Scope: passkeygrant.ScopeDevice, AuthTime: now.Add(-time.Minute).Unix(),
		IssuedAt: now.Unix(), Expires: now.Add(2 * time.Minute).Unix()}
}

func TestSignVerify(t *testing.T) {
	t.Parallel()
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now()
	tok, err := passkeygrant.Sign(key, claims(now))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(tok, passkeygrant.Prefix) {
		t.Fatalf("token %q lacks the prefix", tok)
	}
	c, err := passkeygrant.Verify([]ed25519.PublicKey{other, pub}, tok, now)
	if err != nil || c.RpID != "login.example.com" || c.Origin != testOrigin || c.Scope != passkeygrant.ScopeDevice {
		t.Fatalf("verify: %+v %v", c, err)
	}
	if c.Nonce == "" {
		t.Fatal("Sign did not fill the nonce")
	}
	if _, err := passkeygrant.Verify([]ed25519.PublicKey{other}, tok, now); !errors.Is(err, passkeygrant.ErrSignature) {
		t.Fatalf("other key: %v", err)
	}
	if _, err := passkeygrant.Verify(nil, tok, now); !errors.Is(err, passkeygrant.ErrNoKeys) {
		t.Fatalf("no keys: %v", err)
	}
	if _, err := passkeygrant.Verify([]ed25519.PublicKey{pub}, tok, now.Add(10*time.Minute)); !errors.Is(err, passkeygrant.ErrExpired) {
		t.Fatalf("late: %v", err)
	}
	// A changed payload no longer verifies.
	parts := strings.Split(tok, ".")
	forged := parts[0] + "." + parts[1][:len(parts[1])-2] + "AA." + parts[2]
	if _, err := passkeygrant.Verify([]ed25519.PublicKey{pub}, forged, now); err == nil {
		t.Fatal("forged grant verified")
	}
	// A sign-in grant prefix is not a passkey grant, and neither is a device assertion.
	if _, err := passkeygrant.Verify([]ed25519.PublicKey{pub}, "lg1."+strings.TrimPrefix(tok, passkeygrant.Prefix), now); !errors.Is(err, passkeygrant.ErrMalformed) {
		t.Fatalf("login grant prefix: %v", err)
	}
	if c, err := passkeygrant.Sign(key, claims(now)); err != nil || c == tok {
		t.Fatalf("Sign: %v %q", err, c)
	}
}

func TestSignVerifyScopes(t *testing.T) {
	t.Parallel()
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now()
	for _, scope := range []string{passkeygrant.ScopeOnce, passkeygrant.ScopeSession, passkeygrant.ScopeDevice, passkeygrant.ScopeJob} {
		c := claims(now)
		c.Scope = scope
		switch scope {
		case passkeygrant.ScopeSession:
			c.SessionID = "20261124_101500_abcdef"
		case passkeygrant.ScopeJob:
			c.JobID = "9f2c1ab07d3e"
		}
		tok, err := passkeygrant.Sign(key, c)
		if err != nil {
			t.Fatal(err)
		}
		got, err := passkeygrant.Verify([]ed25519.PublicKey{pub}, tok, now)
		if err != nil || got.Scope != scope {
			t.Fatalf("%s: %+v %v", scope, got, err)
		}
	}
	if passkeygrant.ScopeSession != "session" || passkeygrant.ScopeJob != "job" ||
		passkeygrant.ScopeDevice != "device" || passkeygrant.ScopeOnce != "once" {
		t.Fatal("scope constants are not the strings the hub signs")
	}
}

func TestSignRefusesBadClaims(t *testing.T) {
	t.Parallel()
	_, key, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now()
	for name, mut := range map[string]func(*passkeygrant.Claims){
		"ip rp":            func(c *passkeygrant.Claims) { c.RpID = "127.0.0.1" },
		"upper rp":         func(c *passkeygrant.Claims) { c.RpID = "Login.example.com" },
		"port rp":          func(c *passkeygrant.Claims) { c.RpID = "login.example.com:443" },
		"one label rp":     func(c *passkeygrant.Claims) { c.RpID = "localhost" },
		"http origin":      func(c *passkeygrant.Claims) { c.Origin = "http://login.example.com" },
		"origin path":      func(c *passkeygrant.Claims) { c.Origin = "https://login.example.com/signin" },
		"origin query":     func(c *passkeygrant.Claims) { c.Origin = "https://login.example.com?x=1" },
		"origin userinfo":  func(c *passkeygrant.Claims) { c.Origin = "https://user@login.example.com" },
		"origin empty":     func(c *passkeygrant.Claims) { c.Origin = "" },
		"origin host port": func(c *passkeygrant.Claims) { c.Origin = "https://login.example.com:443" },
		"origin other host": func(c *passkeygrant.Claims) {
			c.Origin = "https://sso.example.com"
		},
		"scope": func(c *passkeygrant.Claims) { c.Scope = "always" },
		"session no id": func(c *passkeygrant.Claims) {
			c.Scope, c.SessionID = passkeygrant.ScopeSession, ""
		},
		"job no id": func(c *passkeygrant.Claims) {
			c.Scope, c.JobID = passkeygrant.ScopeJob, ""
		},
		"job odd id": func(c *passkeygrant.Claims) {
			c.Scope, c.JobID = passkeygrant.ScopeJob, "a b"
		},
		"job id on a device grant": func(c *passkeygrant.Claims) { c.JobID = "9f2c1ab07d3e" },
		"device id":                func(c *passkeygrant.Claims) { c.DeviceID = "d abc" },
		"no user":                  func(c *passkeygrant.Claims) { c.Sub = "" },
		"auth after issue":         func(c *passkeygrant.Claims) { c.AuthTime = c.IssuedAt + 1 },
		"negative auth":            func(c *passkeygrant.Claims) { c.AuthTime = -1 },
		"long title":               func(c *passkeygrant.Claims) { c.ChatTitle = strings.Repeat("é", 500) },
		"long via":                 func(c *passkeygrant.Claims) { c.Via = strings.Repeat("v", 33) },
	} {
		c := claims(now)
		mut(&c)
		if _, err := passkeygrant.Sign(key, c); !errors.Is(err, passkeygrant.ErrClaims) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestVerifyRefusesLongToken(t *testing.T) {
	t.Parallel()
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := passkeygrant.Verify([]ed25519.PublicKey{pub}, passkeygrant.Prefix+strings.Repeat("a", 5000), time.Now()); !errors.Is(err, passkeygrant.ErrMalformed) {
		t.Fatalf("long token: %v", err)
	}
}

func TestVerified(t *testing.T) {
	t.Parallel()
	now := time.Now()
	fresh := claims(now)
	if !passkeygrant.Verified(&fresh) {
		t.Fatal("auth one minute before the grant is verified")
	}
	atWindow := claims(now)
	atWindow.AuthTime = now.Add(-passkeygrant.AuthFreshWindow).Unix()
	if !passkeygrant.Verified(&atWindow) {
		t.Fatal("auth exactly at the window is verified")
	}
	stale := claims(now)
	stale.AuthTime = now.Add(-passkeygrant.AuthFreshWindow - time.Second).Unix()
	if passkeygrant.Verified(&stale) {
		t.Fatal("auth past the window is not verified")
	}
	none := claims(now)
	none.AuthTime = 0
	if passkeygrant.Verified(&none) {
		t.Fatal("no auth time is not verified")
	}
}

func TestLoopbackOrigin(t *testing.T) {
	t.Parallel()
	pub, key, _ := ed25519.GenerateKey(rand.Reader)
	now := time.Now()
	c := claims(now)
	c.RpID = "localhost"
	c.Origin = loopOrigin
	if _, err := passkeygrant.Sign(key, c); !errors.Is(err, passkeygrant.ErrClaims) {
		t.Fatalf("production Sign accepted a loopback origin: %v", err)
	}
	tok, err := passkeygrant.Sign(key, c, passkeygrant.AllowLoopbackOrigin())
	if err != nil {
		t.Fatal(err)
	}
	got, err := passkeygrant.Verify([]ed25519.PublicKey{pub}, tok, now, passkeygrant.AllowLoopbackOrigin())
	if err != nil || got.Origin != loopOrigin {
		t.Fatalf("loopback verify: %+v %v", got, err)
	}
	if _, err := passkeygrant.Verify([]ed25519.PublicKey{pub}, tok, now); !errors.Is(err, passkeygrant.ErrClaims) {
		t.Fatalf("production Verify accepted a loopback origin: %v", err)
	}
	other := claims(now)
	other.RpID = "127.0.0.1"
	other.Origin = "http://127.0.0.1:18731"
	if _, err := passkeygrant.Sign(key, other, passkeygrant.AllowLoopbackOrigin()); err != nil {
		t.Fatalf("loopback ip: %v", err)
	}
	evil := claims(now)
	evil.RpID = "localhost.evil.com"
	evil.Origin = "http://localhost.evil.com:18731"
	if _, err := passkeygrant.Sign(key, evil, passkeygrant.AllowLoopbackOrigin()); !errors.Is(err, passkeygrant.ErrClaims) {
		t.Fatal("the loopback option accepted a non-loopback host")
	}
}

func TestValidOrigin(t *testing.T) {
	t.Parallel()
	for _, o := range []string{testOrigin, "https://login.example.com:8443"} {
		if !passkeygrant.ValidOrigin(o, false) {
			t.Errorf("%q refused", o)
		}
	}
	for _, o := range []string{"http://login.example.com", "https://login.example.com/", "https://login.example.com/a",
		"https://login.example.com?q", "https://u@login.example.com", "ftp://login.example.com",
		"login.example.com", "", "https://Login.Example.com", "https://login..example.com"} {
		if passkeygrant.ValidOrigin(o, false) {
			t.Errorf("%q accepted", o)
		}
	}
	for _, o := range []string{"http://localhost", loopOrigin, "http://127.0.0.1:18731", testOrigin} {
		if !passkeygrant.ValidOrigin(o, true) {
			t.Errorf("loopback %q refused", o)
		}
	}
	for _, o := range []string{"http://localhost.evil.com", "http://example.com", "http://user@localhost", "http://localhost/x"} {
		if passkeygrant.ValidOrigin(o, true) {
			t.Errorf("loopback %q accepted", o)
		}
	}
}
