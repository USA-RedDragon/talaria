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

const passkeyGet = "get"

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
	who      Who
	rpID     string
	origin   string
	selected string
	peer     uint64
	expires  time.Time
}

const maxPasskeyUseReceipts = 128

type pkUseReceipt struct {
	grant   PasskeyGrant
	peer    uint64
	action  string
	expires time.Time
}

// PasskeyRequest is the extension's question before a ceremony: may it
// answer for this site on this tab?
type PasskeyRequest struct {
	TabID      int    `json:"tab_id"`
	RpID       string `json:"rp_id"`
	Origin     string `json:"origin"`
	Selectable bool   `json:"selectable"`
}

// PasskeyDecision is the daemon's answer.
type PasskeyDecision struct {
	Allow      bool   `json:"allow"`
	UV         bool   `json:"uv"`
	Scope      string `json:"scope"`
	ApprovalID string `json:"approval_id"`
	Selection  string `json:"selection,omitempty"`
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
		Action          string   `json:"action"`
		RpID            string   `json:"rp_id"`
		Origin          string   `json:"origin"`
		Token           string   `json:"token"`
		SessionIDs      []string `json:"session_ids"`
		SessionID       string   `json:"session_id"`
		DirectSessionID string   `json:"direct_session_id"`
		GrantID         string   `json:"grant_id"`
		JobID           string   `json:"job_id"`
		JobChecked      bool     `json:"job_checked"`
		TabID           int      `json:"tab_id"`
		Window          string   `json:"window"`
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
		caller, valid := passkeyCaller(a.SessionIDs, a.DirectSessionID, a.JobID, a.JobChecked)
		var grant *PasskeyGrant
		if valid {
			grant = g.passkeyStatus(a.RpID, a.Origin, caller)
		}
		return json.Marshal(map[string]any{"rp_id": a.RpID, "origin": a.Origin, keyGrant: grant})
	case "add":
		gr, err := g.passkeyAdd(ctx, a.Token)
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]any{keyGrant: gr})
	case "revoke":
		if a.GrantID != "" {
			return nil, refuse(PasskeyOpName, "an exact revoke must use revoke_selected")
		}
		return g.passkeyRevoke(a.RpID, a.Origin, a.SessionID, a.JobID, "")
	case "revoke_selected":
		if a.GrantID == "" || a.SessionID != "" || a.JobID != "" {
			return nil, refuse(PasskeyOpName, "an exact revoke needs grant_id alone or with the site")
		}
		return g.passkeyRevoke(a.RpID, a.Origin, "", "", a.GrantID)
	case "arm", "arm_selected":
		if (a.Action == "arm_selected") != (a.GrantID != "") {
			return nil, refuse(PasskeyOpName, "arm_selected requires an exact grant_id")
		}
		caller, valid := passkeyCaller(a.SessionIDs, a.DirectSessionID, a.JobID, a.JobChecked)
		return json.Marshal(map[string]any{"armed": valid && g.arm(a.TabID, a.RpID, a.Origin, caller, a.GrantID)})
	case "creds":
		return g.passkeyCreds(ctx)
	case "open":
		return g.passkeyOpen(ctx, a.RpID, a.Origin, a.Window)
	}
	return nil, refuse(PasskeyOpName, "unknown action %q", a.Action)
}

func passkeyCaller(sessions []string, direct, job string, checked bool) (Who, bool) {
	if len(direct) > 256 || jobID(job) != job || (direct != "" && job != "") {
		return Who{}, false
	}
	return Who{Sessions: sessionIDs(sessions), DirectSessionID: direct, JobID: job, JobChecked: checked}, true
}

func (g *Gate) passkeyRevoke(rpID, origin, sessionID, jobID, id string) (json.RawMessage, error) {
	var found bool
	var err error
	audit := PasskeyAudit{Site: rpID, Origin: origin, Result: "Permission revoked", Action: "Settings"}
	if id != "" {
		var removed PasskeyGrant
		removed, found, err = g.o.PasskeyStore.RevokeExact(rpID, origin, id)
		audit.Site, audit.Origin, audit.Grant, audit.Scope = removed.RpID, removed.Origin, removed.ApprovalID, removed.Scope
		audit.Account, audit.Targets, audit.User, audit.AuthTime = removed.Account, removed.Targets, removed.User, removed.AuthTime
	} else {
		found, err = g.o.PasskeyStore.Revoke(rpID, origin, sessionID, jobID)
	}
	if err != nil {
		return nil, fmt.Errorf("revoke: %w", err)
	}
	if found {
		g.o.PasskeyStore.Audit(audit)
		g.passkeySync()
	}
	return json.Marshal(map[string]any{"revoked": found})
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
	Selection  string `json:"selection,omitempty"`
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
	creds, err := g.readPasskeyCreds(ctx)
	if err != nil {
		return nil, err
	}
	return json.Marshal(creds)
}

type passkeyCredReply struct {
	Creds      []PasskeyCred `json:"creds"`
	Selectable bool          `json:"selectable"`
	Locked     bool          `json:"locked"`
}

func (g *Gate) readPasskeyCreds(ctx context.Context) (passkeyCredReply, error) {
	var in passkeyCredReply
	res, err := g.o.Inner.Call(ctx, "passkey_creds", map[string]any{})
	if err != nil {
		return in, err
	}
	if err := json.Unmarshal(res, &in); err != nil {
		return in, fmt.Errorf("passkey_creds: %w", err)
	}
	if in.Creds == nil || in.Locked {
		in.Creds = []PasskeyCred{}
	}
	for i := range in.Creds {
		c := &in.Creds[i]
		if !in.Selectable || c.Staged || !passkeygrant.ValidSelection(c.Selection) ||
			!passkeygrant.ValidOrigin(c.Origin, g.o.PasskeyLoopback) || passkeygrant.OriginHost(c.Origin) != c.RpID {
			c.Selection = ""
		}
	}
	return in, nil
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
	if selected := g.o.PasskeyStore.selectedFor(rpID, origin, caller); selected != nil {
		return selected
	}
	var best *PasskeyGrant
	for _, gr := range g.o.PasskeyStore.Grants() {
		if gr.Scope != passkeygrant.ScopeSelected && gr.RpID == rpID && gr.Origin == origin && gr.For(caller) &&
			(best == nil || passkeyRank(gr.Scope) > passkeyRank(best.Scope)) {
			g := gr
			best = &g
		}
	}
	return best
}

// arm binds the tab to the caller for one ceremony on the site.
func (g *Gate) arm(tabID int, rpID, origin string, who Who, expected string) bool {
	if tabID <= 0 || !passkeygrant.ValidOrigin(origin, g.o.PasskeyLoopback) || passkeygrant.OriginHost(origin) != rpID ||
		(len(who.Sessions) == 0 && who.JobID == "" && who.DirectSessionID == "") {
		return false
	}
	var selectedID string
	var peer uint64
	if gr := g.o.PasskeyStore.selectedFor(rpID, origin, who); gr != nil {
		selectedID = gr.GrantID
		if source, ok := g.o.Inner.(interface{ PasskeyPeer() uint64 }); ok {
			peer = source.PasskeyPeer()
			if peer == 0 {
				return false
			}
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pkExpiry()
	if expected != "" && expected != selectedID {
		delete(g.pk, tabID)
		return false
	}
	g.pk[tabID] = pkBinding{who: who, rpID: rpID, origin: origin, selected: selectedID, peer: peer, expires: g.o.Now().Add(armTTL)}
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
	if c.Scope == passkeygrant.ScopeSelected {
		if err := g.checkPasskeySelection(ctx, c); err != nil {
			return PasskeyGrant{}, err
		}
	}
	gr, err := g.o.PasskeyStore.Add(c)
	switch {
	case errors.Is(err, ErrNonceUsed):
		return PasskeyGrant{}, refuse(PasskeyOpName, "%v", err)
	case err != nil:
		return PasskeyGrant{}, fmt.Errorf("store the passkey grant: %w", err)
	}
	action := "Pre-approval"
	if gr.Scope == passkeygrant.ScopeSelected {
		action = "Settings"
	}
	g.o.PasskeyStore.Audit(PasskeyAudit{Site: c.RpID, Origin: c.Origin, Grant: c.Nonce, Scope: c.Scope,
		AuthTime: c.AuthTime, Result: "Permission granted", Action: action, Account: gr.Account, Targets: gr.Targets, User: gr.User})
	g.passkeySync()
	return gr, nil
}

func (g *Gate) checkPasskeySelection(ctx context.Context, c *passkeygrant.Claims) error {
	reply, err := g.readPasskeyCreds(ctx)
	if err != nil || !reply.Selectable {
		return refuse(PasskeyOpName, "this browser cannot confirm a selected passkey")
	}
	if reply.Locked {
		return refuse(PasskeyOpName, "unlock passkeys in Firefox on this computer first")
	}
	count, match := 0, false
	for _, cred := range reply.Creds {
		if cred.RpID == c.RpID && cred.Origin == c.Origin && cred.Selection == c.Selection {
			count++
			match = cred.Account == c.Account
		}
	}
	if count != 1 || !match {
		return refuse(PasskeyOpName, "that passkey is no longer selectable for this account and site")
	}
	return nil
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
func (g *Gate) HandlePasskey(ctx context.Context, raw json.RawMessage) (any, error) {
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
	b, bound := g.pk[req.TabID]
	bound = bound && g.o.Now().Before(b.expires) && b.rpID == req.RpID && b.origin == req.Origin
	if bound || b.selected != "" {
		delete(g.pk, req.TabID)
	}
	g.pkExpiry()
	g.mu.Unlock()
	if b.selected != "" {
		peer := broker.PasskeyPeerFromContext(ctx)
		if !bound || !req.Selectable || b.peer != peer {
			return PasskeyDecision{Allow: false}, nil
		}
		gr := g.o.PasskeyStore.selectedFor(req.RpID, req.Origin, b.who)
		if gr == nil || gr.GrantID != b.selected {
			return PasskeyDecision{Allow: false}, nil
		}
		if !g.rememberPasskeyUse(*gr, b.who, peer) {
			return PasskeyDecision{Allow: false}, nil
		}
		return PasskeyDecision{Allow: true, UV: gr.Verified, Scope: gr.Scope, ApprovalID: gr.ApprovalID,
			AuthTime: gr.AuthTime, Selection: gr.Selection}, nil
	}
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

func (g *Gate) rememberPasskeyUse(gr PasskeyGrant, who Who, peer uint64) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.o.Now()
	g.expirePasskeyUses(now)
	if len(g.pkUses) >= maxPasskeyUseReceipts {
		return false
	}
	action := "Chat request"
	if who.JobID != "" {
		action = "Scheduled job"
	}
	g.pkUses = append(g.pkUses, pkUseReceipt{grant: gr, action: action, peer: peer, expires: now.Add(armTTL)})
	return true
}

func (g *Gate) expirePasskeyUses(now time.Time) {
	g.pkUses = slices.DeleteFunc(g.pkUses, func(r pkUseReceipt) bool { return !now.Before(r.expires) })
}

func (g *Gate) takePasskeyUse(rpID, origin, id string, peer uint64) (pkUseReceipt, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.expirePasskeyUses(g.o.Now())
	i := slices.IndexFunc(g.pkUses, func(r pkUseReceipt) bool {
		return r.peer == peer && r.grant.RpID == rpID && r.grant.Origin == origin && r.grant.ApprovalID == id
	})
	if i < 0 {
		return pkUseReceipt{}, false
	}
	out := g.pkUses[i]
	g.pkUses = slices.Delete(g.pkUses, i, i+1)
	return out, true
}

func (g *Gate) selectedPasskeyUse(ctx context.Context, rpID, origin, id string, success, uv bool) error {
	receipt, ok := g.takePasskeyUse(rpID, origin, id, broker.PasskeyPeerFromContext(ctx))
	if !ok {
		return refuse("passkey_use", "no matching selected passkey ceremony")
	}
	gr := receipt.grant
	result := "refused: selected passkey did not sign"
	var err error
	if success {
		result = "ok"
		err = g.o.PasskeyStore.markSelectedUsed(gr)
	}
	g.o.PasskeyStore.Audit(PasskeyAudit{Op: passkeyGet, Site: gr.RpID, Origin: gr.Origin, Grant: gr.ApprovalID,
		Scope: gr.Scope, AuthTime: gr.AuthTime, UP: success, UV: success && uv && gr.Verified, Mode: "pre-approved, unattended",
		Result: result, Action: receipt.action, Account: gr.Account, Targets: gr.Targets, User: gr.User})
	return err
}

// PasskeyUse records the outcome of a ceremony the daemon allowed.
func (g *Gate) PasskeyUse(ctx context.Context, args any) error {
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
	if a.Scope == passkeygrant.ScopeSelected {
		return g.selectedPasskeyUse(ctx, a.RpID, a.Origin, a.ApprovalID, a.Result == "ok", a.UV)
	}
	action := a.Action
	if action == "" {
		action = "Sign-in"
	}
	g.o.PasskeyStore.Audit(PasskeyAudit{Op: passkeyGet, Site: a.RpID, Origin: a.Origin, Grant: a.ApprovalID,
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
	case passkeyGet:
		rep, err := g.o.Vault(ctx, passkeyGet, 0, "")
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
