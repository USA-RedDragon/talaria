package device

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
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
	out.DeviceID = deviceID
	return out, nil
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
