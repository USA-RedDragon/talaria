package grants

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/hubapi"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

// PasskeyOpName is the browser operation that carries the passkey grants.
const PasskeyOpName = "passkey_grants"

// CodeVaultConflict is the error code of a vault write whose version was
// stale: the caller must pull again, merge and retry.
const CodeVaultConflict = "version_conflict"

// ErrVaultConflict is returned by a vault proxy when the hub refused the
// write because another device wrote first.
var ErrVaultConflict = errors.New("the passkey vault changed on the hub; pull and merge again")

// armTTL is how long an armed ceremony binding holds.
const armTTL = 2 * time.Minute

// pkBinding is one armed ceremony: the tab a chat or job asked to sign in
// on, and who asked.
type pkBinding struct {
	who     Who
	rpID    string
	origin  string
	expires time.Time
}

// PasskeyRequest is the extension's question before a ceremony: may it
// answer for this site on this tab?
type PasskeyRequest struct {
	TabID  int    `json:"tab_id"`
	RpID   string `json:"rp_id"`
	Origin string `json:"origin"`
}

// PasskeyDecision is the daemon's answer.
type PasskeyDecision struct {
	Allow      bool   `json:"allow"`
	UV         bool   `json:"uv"`
	Scope      string `json:"scope"`
	ApprovalID string `json:"approval_id"`
	// AuthTime is the approval's verification time (unix seconds, 0 = not
	// verified), so the extension can echo it in its audit report.
	AuthTime int64 `json:"auth_time"`
}

// PasskeySites returns the distinct sites that have an unexpired grant, the
// per-site list the daemon pushes to the extension.
func (g *Gate) PasskeySites() []broker.PasskeySite {
	if g.o.PasskeyStore == nil {
		return []broker.PasskeySite{}
	}
	out := []broker.PasskeySite{}
	for _, gr := range g.o.PasskeyStore.Grants() {
		if !slices.ContainsFunc(out, func(s broker.PasskeySite) bool { return s.RpID == gr.RpID && s.Origin == gr.Origin }) {
			out = append(out, broker.PasskeySite{RpID: gr.RpID, Origin: gr.Origin})
		}
	}
	return out
}

// pushPasskeySites sends the per-site list to the extension.
func (g *Gate) pushPasskeySites() {
	if g.o.ApplyPasskeySites != nil {
		g.o.ApplyPasskeySites(g.PasskeySites())
	}
}

// passkeySync both pushes: hosts and methods, and passkey sites.
func (g *Gate) passkeySync() {
	g.Sync()
	g.pushPasskeySites()
}

// passkeyGrantsOp answers the passkey_grants operation: list, activity,
// status, add, revoke and arm.
func (g *Gate) passkeyGrantsOp(ctx context.Context, args any) (json.RawMessage, error) {
	if g.o.PasskeyStore == nil {
		return nil, refuse(PasskeyOpName, "this daemon does not keep passkey grants")
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	var a struct {
		Action     string   `json:"action"`
		RpID       string   `json:"rp_id"`
		Origin     string   `json:"origin"`
		Token      string   `json:"token"`
		SessionIDs []string `json:"session_ids"`
		SessionID  string   `json:"session_id"`
		JobID      string   `json:"job_id"`
		TabID      int      `json:"tab_id"`
		Window     string   `json:"window"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, refuse(PasskeyOpName, "bad arguments: %v", err)
	}
	switch a.Action {
	case "list":
		return json.Marshal(map[string]any{"grants": g.o.PasskeyStore.Grants()})
	case "activity":
		return json.Marshal(map[string]any{"audit": g.o.PasskeyStore.AuditLog()})
	case "status":
		if a.RpID == "" || a.Origin == "" {
			return nil, refuse(PasskeyOpName, "status needs rp_id and origin")
		}
		caller := Who{Sessions: sessionIDs(a.SessionIDs), JobID: jobID(a.JobID)}
		return json.Marshal(map[string]any{"rp_id": a.RpID, "origin": a.Origin, keyGrant: g.passkeyStatus(a.RpID, a.Origin, caller)})
	case "add":
		gr, err := g.passkeyAdd(ctx, a.Token)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{keyGrant: gr})
	case "revoke":
		found, err := g.o.PasskeyStore.Revoke(a.RpID, a.Origin, a.SessionID, a.JobID)
		if err != nil {
			return nil, fmt.Errorf("revoke: %w", err)
		}
		if found {
			g.o.PasskeyStore.Audit(PasskeyAudit{Site: a.RpID, Origin: a.Origin, Scope: "", Result: "Permission revoked", Action: "Settings"})
		}
		g.passkeySync()
		return json.Marshal(map[string]any{"revoked": found})
	case "arm":
		return json.Marshal(map[string]any{"armed": g.arm(a.TabID, a.RpID, a.Origin, Who{Sessions: sessionIDs(a.SessionIDs), JobID: jobID(a.JobID)})})
	case "creds":
		return g.passkeyCreds(ctx)
	case "open":
		return g.passkeyOpen(ctx, a.RpID, a.Origin, a.Window)
	}
	return nil, refuse(PasskeyOpName, "unknown action %q", a.Action)
}

// PasskeyCred is what the extension reports of one credential it holds:
// metadata only. The daemon decodes into this shape, so key material,
// credential ids and user handles never pass even if an extension sent them.
type PasskeyCred struct {
	RpID string `json:"rp_id"`
	// RpName is the site's own name for itself (rp.name at registration),
	// "" when it sent none.
	RpName     string `json:"rp_name"`
	Origin     string `json:"origin"`
	Account    string `json:"account"`
	Created    int64  `json:"created"`     // unix seconds
	LastBackup int64  `json:"last_backup"` // unix seconds, 0 = never
	Sync       string `json:"sync"`        // synced, pending, off or none
	LastSync   int64  `json:"last_sync"`   // unix seconds
	Staged     bool   `json:"staged,omitempty"`
}

// passkeyWindow reports whether the hub may ask the extension to open the
// window: only Backups and Delete.
func passkeyWindow(w string) bool { return w == "backups" || w == "delete" }

// passkeyCreds asks the extension for its credential metadata.
func (g *Gate) passkeyCreds(ctx context.Context) (json.RawMessage, error) {
	res, err := g.o.Inner.Call(ctx, "passkey_creds", map[string]any{})
	if err != nil {
		return nil, err
	}
	var in struct {
		Creds []PasskeyCred `json:"creds"`
	}
	if err := json.Unmarshal(res, &in); err != nil {
		return nil, fmt.Errorf("passkey_creds: %w", err)
	}
	if in.Creds == nil {
		in.Creds = []PasskeyCred{}
	}
	return json.Marshal(map[string]any{"creds": in.Creds})
}

// passkeyOpen asks the extension to open its own Backups or Delete window
// for a site's passkey. The hub only asks; the user acts in the window.
func (g *Gate) passkeyOpen(ctx context.Context, rpID, origin, window string) (json.RawMessage, error) {
	if !passkeyWindow(window) {
		return nil, refuse(PasskeyOpName, "the hub opens only the backups and delete windows")
	}
	// ValidOrigin holds the host to a relying party id (or, in tests, a
	// loopback host), and the rp id must be exactly that host.
	if rpID == "" || !passkeygrant.ValidOrigin(origin, g.o.PasskeyLoopback) || passkeygrant.OriginHost(origin) != rpID {
		return nil, refuse(PasskeyOpName, "that is not a site Talaria can hold a passkey for")
	}
	res, err := g.o.Inner.Call(ctx, "passkey_open", map[string]any{"rp_id": rpID, "origin": origin, "window": window})
	if err != nil {
		return nil, err
	}
	var out struct {
		Opened bool `json:"opened"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, fmt.Errorf("passkey_open: %w", err)
	}
	return json.Marshal(map[string]any{"opened": out.Opened})
}

// passkeyStatus returns the best grant for the site that holds for the
// caller, or nil.
func (g *Gate) passkeyStatus(rpID, origin string, caller Who) *PasskeyGrant {
	var best *PasskeyGrant
	for _, gr := range g.o.PasskeyStore.Grants() {
		if gr.RpID == rpID && gr.Origin == origin && gr.For(caller) &&
			(best == nil || passkeyRank(gr.Scope) > passkeyRank(best.Scope)) {
			g := gr
			best = &g
		}
	}
	return best
}

// arm binds the tab to the caller for one ceremony on the site.
func (g *Gate) arm(tabID int, rpID, origin string, who Who) bool {
	if tabID <= 0 || rpID == "" || origin == "" || (len(who.Sessions) == 0 && who.JobID == "") {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pkExpiry()
	g.pk[tabID] = pkBinding{who: who, rpID: rpID, origin: origin, expires: g.o.Now().Add(armTTL)}
	return true
}

// pkExpiry drops expired bindings. Call with mu held.
func (g *Gate) pkExpiry() {
	now := g.o.Now()
	for id, b := range g.pk {
		if now.After(b.expires) {
			delete(g.pk, id)
		}
	}
}

// passkeyAdd verifies a passkey grant token and stores it, mirroring the
// sign-in grant add: the hub key must verify it, it must name this device's
// user and id, and its nonce must be new.
func (g *Gate) passkeyAdd(ctx context.Context, token string) (PasskeyGrant, error) {
	keys, err := g.o.Keys.Keys(ctx)
	opts := []passkeygrant.Option{}
	if g.o.PasskeyLoopback {
		opts = append(opts, passkeygrant.AllowLoopbackOrigin())
	}
	var c *passkeygrant.Claims
	if err == nil {
		c, err = g.passkeyVerify(ctx, keys, token, opts)
	}
	if err != nil {
		return PasskeyGrant{}, refuse(PasskeyOpName, "%v", err)
	}
	user, id, err := g.o.Identity(ctx)
	if err != nil || user == "" || id == "" {
		return PasskeyGrant{}, refuse(PasskeyOpName, "cannot confirm this device's user with the hub")
	}
	if c.Sub != user {
		return PasskeyGrant{}, refuse(PasskeyOpName, "passkey grant is for another user")
	}
	if c.DeviceID != id {
		return PasskeyGrant{}, refuse(PasskeyOpName, "passkey grant is for another computer")
	}
	gr, err := g.o.PasskeyStore.Add(c)
	switch {
	case errors.Is(err, ErrNonceUsed):
		return PasskeyGrant{}, refuse(PasskeyOpName, "%v", err)
	case err != nil:
		return PasskeyGrant{}, fmt.Errorf("store the passkey grant: %w", err)
	}
	g.o.PasskeyStore.Audit(PasskeyAudit{Site: c.RpID, Origin: c.Origin, Grant: c.Nonce, Scope: c.Scope,
		AuthTime: c.AuthTime, Result: "Permission granted", Action: "Pre-approval"})
	g.passkeySync()
	return gr, nil
}

// passkeyVerify checks token with keys; when no key fits it fetches the hub
// keys again (at most once a minute) and tries once more.
func (g *Gate) passkeyVerify(ctx context.Context, keys []ed25519.PublicKey, token string, opts []passkeygrant.Option) (*passkeygrant.Claims, error) {
	c, err := passkeygrant.Verify(keys, token, g.o.Now(), opts...)
	if errors.Is(err, passkeygrant.ErrSignature) || errors.Is(err, passkeygrant.ErrNoKeys) {
		fresh, ferr := g.o.Keys.Refresh(ctx)
		if ferr == nil && len(fresh) > 0 {
			return passkeygrant.Verify(fresh, token, g.o.Now(), opts...)
		}
	}
	return c, err
}

// HandlePasskey answers the extension's passkey_request: the only place a
// once grant is consumed. A bound tab acts for its chat or job; any other
// tab acts as the user's own, so only device and once grants hold.
func (g *Gate) HandlePasskey(_ context.Context, raw json.RawMessage) (any, error) {
	if g.o.PasskeyStore == nil {
		return nil, refuse("passkey_request", "this daemon does not keep passkey grants")
	}
	var req PasskeyRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, refuse("passkey_request", "bad arguments: %v", err)
	}
	if req.TabID <= 0 {
		return nil, refuse("passkey_request", "bad tab")
	}
	loopback := g.o.PasskeyLoopback
	if !passkeygrant.ValidOrigin(req.Origin, loopback) ||
		passkeygrant.OriginHost(req.Origin) != req.RpID {
		return nil, refuse("passkey_request", "the origin does not match the site")
	}
	g.mu.Lock()
	g.pkExpiry()
	b, bound := g.pk[req.TabID]
	if bound && (b.rpID != req.RpID || b.origin != req.Origin) {
		bound = false
	}
	if bound {
		delete(g.pk, req.TabID)
	}
	g.mu.Unlock()
	caller := Who{}
	if bound {
		caller = b.who
	}
	gr, ok, err := g.o.PasskeyStore.Consume(req.RpID, req.Origin, caller)
	if err != nil {
		return nil, fmt.Errorf("consume the passkey grant: %w", err)
	}
	if !ok {
		g.o.PasskeyStore.Audit(PasskeyAudit{Site: req.RpID, Origin: req.Origin, Result: "refused: no approval",
			Action: passkeyAction(bound)})
		g.passkeySync()
		return PasskeyDecision{Allow: false}, nil
	}
	g.passkeySync()
	return PasskeyDecision{Allow: true, UV: gr.Verified, Scope: gr.Scope, ApprovalID: gr.ApprovalID, AuthTime: gr.AuthTime}, nil
}

// HandlePasskeyCall routes one reverse-RPC call from the extension: a
// ceremony request or its outcome report.
func (g *Gate) HandlePasskeyCall(ctx context.Context, kind string, raw json.RawMessage) (any, error) {
	switch kind {
	case "request":
		return g.HandlePasskey(ctx, raw)
	case "use":
		var args any
		if err := json.Unmarshal(raw, &args); err != nil {
			return nil, refuse("passkey_use", "bad arguments: %v", err)
		}
		return nil, g.PasskeyUse(ctx, args)
	}
	return nil, refuse("passkey", "unknown call %q", kind)
}

// PasskeyUse records the outcome of a ceremony the daemon allowed.
func (g *Gate) PasskeyUse(_ context.Context, args any) error {
	if g.o.PasskeyStore == nil {
		return nil
	}
	raw, err := json.Marshal(args)
	if err != nil {
		return err
	}
	var a struct {
		RpID       string `json:"rp_id"`
		Origin     string `json:"origin"`
		ApprovalID string `json:"approval_id"`
		Scope      string `json:"scope"`
		AuthTime   int64  `json:"auth_time"`
		UV         bool   `json:"uv"`
		Result     string `json:"result"`
		Action     string `json:"action"`
		Account    string `json:"account"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return refuse("passkey_use", "bad arguments: %v", err)
	}
	if a.RpID == "" || a.Result == "" {
		return refuse("passkey_use", "needs rp_id and result")
	}
	action := a.Action
	if action == "" {
		action = "Sign-in"
	}
	g.o.PasskeyStore.Audit(PasskeyAudit{Op: "get", Site: a.RpID, Origin: a.Origin, Grant: a.ApprovalID,
		Scope: a.Scope, AuthTime: a.AuthTime, UP: true, UV: a.UV, Mode: "pre-approved, unattended",
		Result: a.Result, Action: action, Account: a.Account})
	return nil
}

// passkeyAction names who asked for a ceremony.
func passkeyAction(bound bool) string {
	if bound {
		return "Chat request"
	}
	return "Sign-in"
}

// HandleVault proxies the extension's vault get and put to the hub. The
// daemon never sees plaintext: the blob is end-to-end encrypted.
func (g *Gate) HandleVault(ctx context.Context, raw json.RawMessage) (any, error) {
	if g.o.Vault == nil {
		return nil, refuse("passkey_vault", "passkey sync is not configured")
	}
	var a struct {
		Action  string `json:"action"`
		Version int64  `json:"version"`
		Vault   string `json:"vault"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, refuse("passkey_vault", "bad arguments: %v", err)
	}
	switch a.Action {
	case "get":
		rep, err := g.o.Vault(ctx, "get", 0, "")
		if err != nil {
			return nil, vaultError(err)
		}
		return map[string]any{"version": rep.Version, "vault": rep.Vault, "computers": computersOf(rep)}, nil
	case "put":
		if len(a.Vault) > 256*1024 {
			return nil, refuse("passkey_vault", "the vault is too large")
		}
		rep, err := g.o.Vault(ctx, "put", a.Version, a.Vault)
		if err != nil {
			return nil, vaultError(err)
		}
		return map[string]any{"version": rep.Version, "computers": computersOf(rep)}, nil
	}
	return nil, refuse("passkey_vault", "unknown action %q", a.Action)
}

// computersOf is the hub's list of computers with the vault, never nil so
// the extension always gets a list.
func computersOf(rep hubapi.VaultReply) []hubapi.VaultComputer {
	if rep.Computers == nil {
		return []hubapi.VaultComputer{}
	}
	return rep.Computers
}

// vaultError maps a hub vault error to its broker answer.
func vaultError(err error) error {
	if errors.Is(err, ErrVaultConflict) {
		return &broker.Error{Op: "passkey_vault", Code: CodeVaultConflict, Message: "the vault changed on the hub; pull and merge again"}
	}
	slog.Warn("Could not reach the passkey vault on the hub", "error", err)
	return &broker.Error{Op: "passkey_vault", Code: "unavailable", Message: "the hub is not reachable"}
}
