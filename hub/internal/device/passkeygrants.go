package device

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

// keyToken is the JSON key a grant token travels under.
const keyToken = "token"

// passkeyGrantLifetime is how long the device has to take a signed passkey
// grant.
const passkeyGrantLifetime = 2 * time.Minute

// PasskeyGrants lists the passkey grants of a computer and its recent
// activity.
func (p *Plugin) PasskeyGrants(ctx context.Context, deviceID string) (hub.PasskeyGrantList, error) {
	var out hub.PasskeyGrantList
	return out, p.call(ctx, http.MethodGet, "/devices/"+url.PathEscape(deviceID)+"/passkey-grants", nil, &out)
}

// AddPasskeyGrant sends a signed passkey grant to a computer.
func (p *Plugin) AddPasskeyGrant(ctx context.Context, deviceID, token string) error {
	return p.call(ctx, http.MethodPost, "/devices/"+url.PathEscape(deviceID)+"/passkey-grants", map[string]string{keyToken: token}, nil)
}

// RevokePasskeyGrant takes back the passkey grants of a site on a computer.
func (p *Plugin) RevokePasskeyGrant(ctx context.Context, deviceID, rpID, origin string) (bool, error) {
	var out struct {
		Revoked bool `json:"revoked"`
	}
	path := "/devices/" + url.PathEscape(deviceID) + "/passkey-grants/" + url.PathEscape(rpID) +
		"?origin=" + url.QueryEscape(origin)
	err := p.call(ctx, http.MethodDelete, path, nil, &out)
	return out.Revoked, err
}

// OpenPasskeyWindow asks a computer's extension to open a passkey window.
func (p *Plugin) OpenPasskeyWindow(ctx context.Context, deviceID, rpID, origin, window string) (bool, error) {
	var out struct {
		Opened bool `json:"opened"`
	}
	path := "/devices/" + url.PathEscape(deviceID) + "/passkey-grants/" + url.PathEscape(rpID) + "/open"
	err := p.call(ctx, http.MethodPost, path, map[string]string{"origin": origin, "window": window}, &out)
	return out.Opened, err
}

var _ hub.PasskeyGrants = (*Server)(nil)

// GrantPasskey signs a passkey grant for the computer and sends it to the
// plugin. See hub.PasskeyGrants.
func (s *Server) GrantPasskey(ctx context.Context, req hub.PasskeyGrantRequest) error {
	d, b, err := s.computer(ctx, req.User, req.DeviceID)
	if err != nil {
		return err
	}
	if d.BackendID != req.BackendID {
		return hub.ErrUnknownDevice
	}
	if !passkeygrant.ValidRpID(req.RpID) || !passkeygrant.ValidOrigin(req.Origin, false) ||
		passkeygrant.OriginHost(req.Origin) != req.RpID {
		return fmt.Errorf("%w: that is not a site Talaria can hold a passkey for", hub.ErrBadValue)
	}
	if req.AuthTime != 0 && req.AuthTime > s.opts.Now().Unix() {
		return fmt.Errorf("%w: the verification time is in the future", hub.ErrBadValue)
	}
	now := s.opts.Now()
	title := req.ChatTitle
	if utf8.RuneCountInString(title) > passkeygrant.MaxTitleLen {
		title = string([]rune(title)[:passkeygrant.MaxTitleLen])
	}
	token, err := passkeygrant.Sign(s.opts.Key, passkeygrant.Claims{Sub: req.User, DeviceID: d.ID, RpID: req.RpID,
		Origin: req.Origin, Scope: req.Scope, SessionID: req.SessionID, JobID: req.JobID, ChatTitle: title,
		Via: req.Via, AuthTime: req.AuthTime, IssuedAt: now.Unix(), Expires: now.Add(passkeyGrantLifetime).Unix()})
	if err != nil {
		return fmt.Errorf("%w: %w", hub.ErrBadValue, err)
	}
	cctx, cancel := context.WithTimeout(ctx, pluginTimeout)
	defer cancel()
	return loginGrantError(b.plugin.AddPasskeyGrant(cctx, d.ID, token))
}

// PasskeyGrants lists what one of user's computers allows with passkeys. See
// hub.PasskeyGrants.
func (s *Server) PasskeyGrants(ctx context.Context, user, deviceID string) (hub.PasskeyGrantList, error) {
	_, b, err := s.computer(ctx, user, deviceID)
	if err != nil {
		return hub.PasskeyGrantList{}, err
	}
	cctx, cancel := context.WithTimeout(ctx, pluginTimeout)
	defer cancel()
	out, err := b.plugin.PasskeyGrants(cctx, deviceID)
	if err != nil {
		return hub.PasskeyGrantList{}, loginGrantError(err)
	}
	if out.Grants == nil {
		out.Grants = []hub.PasskeyGrant{}
	}
	if out.Audit == nil {
		out.Audit = []hub.PasskeyAudit{}
	}
	if out.Creds == nil {
		out.Creds = []hub.PasskeyCred{}
	}
	for i, c := range out.Creds {
		if c.Staged || out.Locked || !out.Selectable || !passkeygrant.ValidSelection(c.Selection) {
			out.Creds[i].Selection = ""
		}
	}
	out.DeviceID = deviceID
	joinAccounts(&out)
	return out, nil
}

// joinAccounts puts the account of a site's credential on its grants and
// activity rows, when the computer did not.
func joinAccounts(l *hub.PasskeyGrantList) {
	byRP := map[string]hub.PasskeyCred{}
	for _, c := range l.Creds {
		if c.Staged {
			continue
		}
		if _, exists := byRP[c.RpID]; exists {
			byRP[c.RpID] = hub.PasskeyCred{}
			continue
		}
		byRP[c.RpID] = c
	}
	for i := range l.Grants {
		g := &l.Grants[i]
		if c := byRP[g.RpID]; g.Account == "" && g.Scope != passkeygrant.ScopeSelected && (g.Origin == "" || g.Origin == c.Origin) {
			g.Account = c.Account
		}
	}
	for i := range l.Audit {
		a := &l.Audit[i]
		if c := byRP[a.Site]; a.Account == "" && a.Scope != passkeygrant.ScopeSelected && (a.Origin == "" || a.Origin == c.Origin) {
			a.Account = c.Account
		}
	}
}

// OpenPasskeyWindow asks one of user's computers to open its extension's
// Backups or Delete window for a site's passkey. See hub.PasskeyGrants.
func (s *Server) OpenPasskeyWindow(ctx context.Context, user, deviceID, rpID, origin, window string) (bool, error) {
	_, b, err := s.computer(ctx, user, deviceID)
	if err != nil {
		return false, err
	}
	if !slices.Contains(hub.PasskeyWindows(), window) {
		return false, fmt.Errorf("%w: the hub opens only the Backups and Delete windows", hub.ErrBadValue)
	}
	if !passkeygrant.ValidRpID(rpID) || passkeygrant.OriginHost(origin) != rpID {
		return false, fmt.Errorf("%w: that is not a site Talaria can hold a passkey for", hub.ErrBadValue)
	}
	cctx, cancel := context.WithTimeout(ctx, pluginTimeout)
	defer cancel()
	ok, err := b.plugin.OpenPasskeyWindow(cctx, deviceID, rpID, origin, window)
	return ok, loginGrantError(err)
}

// RevokePasskeyGrant takes back the passkey grants of a site on one of user's
// computers. See hub.PasskeyGrants.
func (s *Server) RevokePasskeyGrant(ctx context.Context, user, deviceID, rpID, origin string) (bool, error) {
	_, b, err := s.computer(ctx, user, deviceID)
	if err != nil {
		return false, err
	}
	if !passkeygrant.ValidRpID(rpID) || passkeygrant.OriginHost(origin) != rpID {
		return false, fmt.Errorf("%w: that is not a site Talaria can hold a passkey for", hub.ErrBadValue)
	}
	cctx, cancel := context.WithTimeout(ctx, pluginTimeout)
	defer cancel()
	ok, err := b.plugin.RevokePasskeyGrant(cctx, deviceID, rpID, origin)
	return ok, loginGrantError(err)
}
