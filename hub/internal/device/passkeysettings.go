package device

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

var _ hub.SelectedPasskeyGrants = (*Server)(nil)

func (s *Server) GrantSelectedPasskey(ctx context.Context, user, deviceID string, req hub.SelectedPasskeyRequest, lookup hub.PasskeyTargetLookup) (hub.PasskeyGrant, error) {
	at, ok := hub.PasskeySettingsAuth(ctx)
	if !ok {
		return hub.PasskeyGrant{}, hub.ErrForbidden
	}
	if !passkeyAuthFresh(at, s.opts.Now()) {
		return hub.PasskeyGrant{}, hub.ErrPasskeyRecentSignIn
	}
	d, b, err := s.computer(ctx, user, deviceID)
	if err != nil {
		return hub.PasskeyGrant{}, err
	}
	origin, err := selectedPasskeyOrigin(req.Origin)
	if err != nil {
		return hub.PasskeyGrant{}, err
	}
	if !passkeygrant.ValidSelection(req.Selection) || len(req.Targets) == 0 {
		return hub.PasskeyGrant{}, fmt.Errorf("%w: choose a passkey and at least one job or chat", hub.ErrBadValue)
	}
	cctx, cancel := context.WithTimeout(ctx, pluginTimeout)
	defer cancel()
	l, err := b.plugin.PasskeyGrants(cctx, d.ID)
	if err != nil {
		return hub.PasskeyGrant{}, loginGrantError(err)
	}
	claims := passkeygrant.Claims{Sub: user, DeviceID: d.ID, Origin: origin, RpID: passkeygrant.OriginHost(origin),
		Scope: passkeygrant.ScopeSelected, Selection: req.Selection, Via: passkeygrant.ViaSettings, AuthTime: at}
	claims.Account, err = selectedPasskeyAccount(l, &claims)
	if err != nil {
		return hub.PasskeyGrant{}, err
	}
	claims.Targets, err = resolvePasskeyTargets(cctx, user, d.ID, req.Targets, lookup)
	if err != nil {
		return hub.PasskeyGrant{}, err
	}
	return s.deliverSelectedPasskey(cctx, b.plugin, claims)
}

func passkeyAuthFresh(at int64, now time.Time) bool {
	return at > 0 && passkeygrant.Verified(&passkeygrant.Claims{AuthTime: at, IssuedAt: now.Unix()})
}

func selectedPasskeyOrigin(raw string) (string, error) {
	bad := fmt.Errorf("%w: enter a valid HTTPS site address", hub.ErrBadValue)
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.ContainsAny(raw, "\\*") || strings.ContainsFunc(raw, unicode.IsSpace) {
		return "", bad
	}
	if scheme, _, explicit := strings.Cut(raw, "://"); !explicit || strings.ContainsAny(scheme, "/?#") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || u.User != nil || u.Opaque != "" {
		return "", bad
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if !passkeygrant.ValidRpID(host) || (u.Host != u.Hostname() && (port == "" || u.Host != u.Hostname()+":"+port)) {
		return "", bad
	}
	last := host[strings.LastIndexByte(host, '.')+1:]
	if strings.HasPrefix(last, "0x") && strings.Trim(last[2:], "0123456789abcdef") == "" {
		return "", bad
	}
	origin := "https://" + host
	if port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return "", bad
		}
		if n != 443 {
			origin += ":" + strconv.FormatUint(n, 10)
		}
	}
	return origin, nil
}

func selectedPasskeyAccount(l hub.PasskeyGrantList, c *passkeygrant.Claims) (string, error) {
	if !l.Selectable {
		return "", hub.ErrSelectedPasskeysUnsupported
	}
	if l.Locked {
		return "", hub.ErrPasskeyLocked
	}
	account := ""
	for _, cred := range l.Creds {
		if cred.Selection != c.Selection || cred.RpID != c.RpID || cred.Origin != c.Origin || cred.Staged {
			continue
		}
		if account != "" || strings.TrimSpace(cred.Account) == "" {
			return "", hub.ErrPasskeySelection
		}
		account = cred.Account
	}
	if account == "" {
		return "", hub.ErrPasskeySelection
	}
	return account, nil
}

func resolvePasskeyTargets(ctx context.Context, user, deviceID string, refs []hub.PasskeyTargetRef, lookup hub.PasskeyTargetLookup) ([]passkeygrant.Target, error) {
	if lookup == nil {
		return nil, hub.ErrPasskeyTargetsUnavailable
	}
	available, err := lookup(ctx, user, deviceID)
	if err != nil {
		return nil, hub.ErrPasskeyTargetsUnavailable
	}
	byRef := make(map[hub.PasskeyTargetRef]passkeygrant.Target, len(available))
	for _, target := range available {
		ref := hub.PasskeyTargetRef{Kind: target.Kind, ID: target.ID}
		if _, exists := byRef[ref]; exists {
			return nil, hub.ErrPasskeyTargetsUnavailable
		}
		byRef[ref] = target
	}
	selected := make([]passkeygrant.Target, 0, len(refs))
	for _, ref := range refs {
		target, exists := byRef[ref]
		if !exists {
			return nil, fmt.Errorf("%w: choose distinct jobs or chats that are available on this computer", hub.ErrBadValue)
		}
		selected = append(selected, target)
		delete(byRef, ref)
	}
	return selected, nil
}

func (s *Server) deliverSelectedPasskey(ctx context.Context, p *Plugin, c passkeygrant.Claims) (hub.PasskeyGrant, error) {
	now := s.opts.Now()
	if !passkeyAuthFresh(c.AuthTime, now) {
		return hub.PasskeyGrant{}, hub.ErrPasskeyRecentSignIn
	}
	c.IssuedAt = now.Unix()
	c.Expires = now.Add(passkeyGrantLifetime).Unix()
	c.Nonce = passkeygrant.NewNonce()
	token, err := passkeygrant.Sign(s.opts.Key, c)
	if err != nil || len(token) > passkeygrant.MaxEncodedLen {
		return hub.PasskeyGrant{}, fmt.Errorf("%w: could not save these jobs or chats in one permission", hub.ErrBadValue)
	}
	if err := p.AddPasskeyGrant(ctx, c.DeviceID, token); err != nil {
		return hub.PasskeyGrant{}, loginGrantError(err)
	}
	list, err := p.PasskeyGrants(ctx, c.DeviceID)
	if err != nil {
		return hub.PasskeyGrant{}, hub.ErrPasskeyGrantUnconfirmed
	}
	grant, ok := passkeyGrantByID(list.Grants, c.Nonce)
	if !ok || grant.Scope != c.Scope || grant.RpID != c.RpID || grant.Origin != c.Origin || grant.User != c.Sub ||
		grant.Selection != c.Selection || grant.Account != c.Account || !slices.Equal(grant.Targets, c.Targets) ||
		grant.Via != c.Via || grant.AuthTime != c.AuthTime || !grant.Verified || grant.JobID != "" || grant.SessionID != "" {
		return hub.PasskeyGrant{}, hub.ErrPasskeyGrantUnconfirmed
	}
	return grant, nil
}

func passkeyGrantByID(grants []hub.PasskeyGrant, id string) (hub.PasskeyGrant, bool) {
	var out hub.PasskeyGrant
	for _, grant := range grants {
		if grant.GrantID != id {
			continue
		}
		if out.GrantID != "" {
			return hub.PasskeyGrant{}, false
		}
		out = grant
	}
	return out, out.GrantID != ""
}

func (s *Server) RevokeSelectedPasskey(ctx context.Context, user, deviceID, rpID, origin, grantID string) (bool, error) {
	if _, ok := hub.PasskeySettingsAuth(ctx); !ok {
		return false, hub.ErrForbidden
	}
	d, b, err := s.computer(ctx, user, deviceID)
	if err != nil {
		return false, err
	}
	canonical, err := selectedPasskeyOrigin(origin)
	if err != nil || canonical != origin || passkeygrant.OriginHost(origin) != rpID || !validSelectedGrantID(grantID) {
		return false, fmt.Errorf("%w: choose one permission for its exact site", hub.ErrBadValue)
	}
	cctx, cancel := context.WithTimeout(ctx, pluginTimeout)
	defer cancel()
	l, err := b.plugin.PasskeyGrants(cctx, d.ID)
	if err != nil {
		return false, loginGrantError(err)
	}
	g, exists := passkeyGrantByID(l.Grants, grantID)
	if !exists || g.User != user || g.Scope != passkeygrant.ScopeSelected || g.RpID != rpID || g.Origin != origin {
		return false, nil
	}
	revoked, err := b.plugin.revokeSelectedPasskey(cctx, d.ID, rpID, origin, grantID)
	if err != nil || !revoked {
		return false, err
	}
	l, err = b.plugin.PasskeyGrants(cctx, d.ID)
	if err != nil || slices.ContainsFunc(l.Grants, func(g hub.PasskeyGrant) bool { return g.GrantID == grantID }) {
		return false, hub.ErrPasskeyGrantUnconfirmed
	}
	return true, nil
}

func validSelectedGrantID(id string) bool {
	const nonceBytes = 16
	if len(id) != base64.RawURLEncoding.EncodedLen(nonceBytes) {
		return false
	}
	_, err := base64.RawURLEncoding.Strict().DecodeString(id)
	return err == nil && !strings.ContainsAny(id, "\r\n")
}

func (p *Plugin) revokeSelectedPasskey(ctx context.Context, deviceID, rpID, origin, grantID string) (bool, error) {
	var out struct {
		Revoked bool `json:"revoked"`
	}
	query := url.Values{"origin": {origin}, "grant_id": {grantID}}
	path := "/devices/" + url.PathEscape(deviceID) + "/passkey-grants/" + url.PathEscape(rpID) + "/selected?" + query.Encode()
	err := p.call(ctx, http.MethodDelete, path, nil, &out)
	var pe *PluginError
	if errors.As(err, &pe) && pe.Status == http.StatusNotFound {
		return false, hub.ErrSelectedPasskeysUnsupported
	}
	return out.Revoked, loginGrantError(err)
}
