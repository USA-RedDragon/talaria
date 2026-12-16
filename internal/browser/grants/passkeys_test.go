package grants_test

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/grants"
	"github.com/USA-RedDragon/talaria/logingrant"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

// passkeyStoreRig builds a PasskeyStore on a temp directory with a fixed clock.
const pkChat = "chat"

const pkGet2 = "get"

const pkVia = "web"

const pkRp = "login.example.com"

const pkOrigin = "https://login.example.com"

func passkeyStoreRig(t *testing.T) (*grants.PasskeyStore, *time.Time) {
	t.Helper()
	now := time.Now()
	s, err := grants.OpenPasskeyStore(filepath.Join(t.TempDir(), "state", grants.PasskeyFileName), func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	return s, &now
}

func passkeyClaims(now time.Time, mod func(*passkeygrant.Claims)) *passkeygrant.Claims {
	c := &passkeygrant.Claims{Sub: testUser, DeviceID: pkDevice, RpID: pkRp, Origin: pkOrigin,
		Scope: passkeygrant.ScopeDevice, SessionID: "s1", ChatTitle: pkChat, Via: pkVia, AuthTime: now.Add(-time.Minute).Unix(),
		IssuedAt: now.Unix(), Expires: now.Add(2 * time.Minute).Unix(), Nonce: "nonce-aaaaaaaaaaaaaaaaaaaaaa"}
	if mod != nil {
		mod(c)
	}
	return c
}

func TestPasskeyStoreAddAndList(t *testing.T) {
	t.Parallel()
	s, now := passkeyStoreRig(t)
	g, err := s.Add(passkeyClaims(*now, nil))
	if err != nil {
		t.Fatal(err)
	}
	if g.RpID != "login.example.com" || g.Origin != "https://login.example.com" || g.Scope != passkeygrant.ScopeDevice {
		t.Fatalf("grant = %+v", g)
	}
	if g.ApprovalID == "" {
		t.Fatal("the grant has no approval id")
	}
	if !g.Verified {
		t.Fatal("auth one minute before the grant is verified")
	}
	all := s.Grants()
	if len(all) != 1 || all[0].ApprovalID != g.ApprovalID {
		t.Fatalf("list = %+v", all)
	}
}

func TestPasskeyStoreAddNeedsNonce(t *testing.T) {
	t.Parallel()
	s, now := passkeyStoreRig(t)
	if _, err := s.Add(passkeyClaims(*now, func(c *passkeygrant.Claims) { c.Nonce = "" })); err == nil {
		t.Fatal("Add accepted a grant without a nonce")
	}
}

func TestPasskeyStoreReplayRefused(t *testing.T) {
	t.Parallel()
	s, now := passkeyStoreRig(t)
	if _, err := s.Add(passkeyClaims(*now, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(passkeyClaims(*now, nil)); !errors.Is(err, grants.ErrNonceUsed) {
		t.Fatalf("replay: %v", err)
	}
}

func TestPasskeyStoreReloadKeepsGrantsAndAudit(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "state", grants.PasskeyFileName)
	now := time.Now()
	s, err := grants.OpenPasskeyStore(path, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	g, err := s.Add(passkeyClaims(now, nil))
	if err != nil {
		t.Fatal(err)
	}
	s.Audit(grants.PasskeyAudit{Op: pkGet2, Site: g.RpID, Result: "ok"})
	again, err := grants.OpenPasskeyStore(path, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if got := again.Grants(); len(got) != 1 {
		t.Fatalf("reloaded grants = %+v", got)
	}
	if got := again.AuditLog(); len(got) != 1 || got[0].Result != "ok" {
		t.Fatalf("reloaded audit = %+v", got)
	}
}

func TestPasskeyStoreConsume(t *testing.T) {
	t.Parallel()
	s, now := passkeyStoreRig(t)
	if _, err := s.Add(passkeyClaims(*now, func(c *passkeygrant.Claims) { c.Scope = passkeygrant.ScopeOnce })); err != nil {
		t.Fatal(err)
	}
	who := grants.Who{Sessions: []string{"s1"}}
	g, ok, err := s.Consume(pkRp, pkOrigin, who)
	if err != nil || !ok || g.Scope != passkeygrant.ScopeOnce {
		t.Fatalf("consume: %+v %v %v", g, ok, err)
	}
	if got := s.Grants(); len(got) != 0 {
		t.Fatalf("once grant stayed: %+v", got)
	}
	if _, ok, _ := s.Consume(pkRp, pkOrigin, who); ok {
		t.Fatal("a second ceremony consumed the once grant again")
	}
}

func TestPasskeyStoreConsumePicksBestScopeAndKeepsDeviceGrant(t *testing.T) {
	t.Parallel()
	s, now := passkeyStoreRig(t)
	if _, err := s.Add(passkeyClaims(*now, func(c *passkeygrant.Claims) {
		c.Scope, c.SessionID = passkeygrant.ScopeSession, "s9"
	})); err != nil {
		t.Fatal(err)
	}
	// A session grant only holds for its own chat.
	if _, ok, _ := s.Consume(pkRp, pkOrigin, grants.Who{Sessions: []string{"other"}}); ok {
		t.Fatal("another chat consumed a session grant")
	}
	if _, err := s.Add(passkeyClaims(*now, func(c *passkeygrant.Claims) {
		c.Scope = passkeygrant.ScopeDevice
		c.Nonce = "other-nonce-aaaaaaaaaaaaaaaaaaaaa"
	})); err != nil {
		t.Fatal(err)
	}
	g, ok, _ := s.Consume(pkRp, pkOrigin, grants.Who{Sessions: []string{"s9"}})
	if !ok || g.Scope != passkeygrant.ScopeDevice {
		t.Fatalf("consume = %+v %v, want the device grant", g, ok)
	}
	if got := s.Grants(); len(got) != 2 {
		t.Fatalf("the session grant was consumed: %+v", got)
	}
}

func TestPasskeyStoreOnceGrantExpires(t *testing.T) {
	t.Parallel()
	s, now := passkeyStoreRig(t)
	if _, err := s.Add(passkeyClaims(*now, func(c *passkeygrant.Claims) { c.Scope = passkeygrant.ScopeOnce })); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(passkeygrant.OnceLifetime + time.Minute)
	if got := s.Grants(); len(got) != 0 {
		t.Fatalf("expired once grant stayed: %+v", got)
	}
	if _, ok, _ := s.Consume(pkRp, pkOrigin, grants.Who{}); ok {
		t.Fatal("an expired once grant was consumed")
	}
}

func TestPasskeyStoreSessionGrantExpiryExtendsOnUse(t *testing.T) {
	t.Parallel()
	s, now := passkeyStoreRig(t)
	if _, err := s.Add(passkeyClaims(*now, func(c *passkeygrant.Claims) {
		c.Scope, c.SessionID = passkeygrant.ScopeSession, "s1"
	})); err != nil {
		t.Fatal(err)
	}
	*now = now.Add(passkeygrant.SessionLifetime - time.Minute)
	if _, ok, _ := s.Consume(pkRp, pkOrigin, grants.Who{Sessions: []string{"s1"}}); !ok {
		t.Fatal("the session grant did not hold for its chat")
	}
	*now = now.Add(passkeygrant.SessionLifetime + time.Minute)
	if got := s.Grants(); len(got) != 0 {
		t.Fatalf("an unused session grant stayed forever: %+v", got)
	}
}

func TestPasskeyStoreRevoke(t *testing.T) {
	t.Parallel()
	s, now := passkeyStoreRig(t)
	if _, err := s.Add(passkeyClaims(*now, nil)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Add(passkeyClaims(*now, func(c *passkeygrant.Claims) {
		c.Scope, c.SessionID = passkeygrant.ScopeSession, "s2"
		c.Nonce = "other-nonce-aaaaaaaaaaaaaaaaaaaaa"
	})); err != nil {
		t.Fatal(err)
	}
	ok, err := s.Revoke(pkRp, pkOrigin, "s2", "")
	if err != nil || !ok {
		t.Fatalf("revoke session: %v %v", ok, err)
	}
	if got := s.Grants(); len(got) != 1 || got[0].Scope != passkeygrant.ScopeDevice {
		t.Fatalf("revoke took the device grant too: %+v", got)
	}
	ok, err = s.Revoke(pkRp, pkOrigin, "", "")
	if err != nil || !ok {
		t.Fatalf("revoke all: %v %v", ok, err)
	}
	if got := s.Grants(); len(got) != 0 {
		t.Fatalf("grants left: %+v", got)
	}
	if ok, _ := s.Revoke(pkRp, pkOrigin, "", ""); ok {
		t.Fatal("revoking again found a grant")
	}
}

func TestPasskeyStoreAuditCapsAndHidesNothing(t *testing.T) {
	t.Parallel()
	s, _ := passkeyStoreRig(t)
	for i := 0; i < 250; i++ {
		s.Audit(grants.PasskeyAudit{Op: pkGet2, Site: pkRp, Result: "ok", Action: pkSignin})
	}
	got := s.AuditLog()
	if len(got) != 200 {
		t.Fatalf("audit kept %d records, want 200", len(got))
	}
	if got[0].Result != "ok" || got[0].Action != "Sign-in" {
		t.Fatalf("newest record is not first: %+v", got[0])
	}
	_ = logingrant.ScopeDevice // keep the import shape stable
}
