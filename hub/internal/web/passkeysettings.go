package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

type settingsVerificationKey struct{}

func (s *Server) settingsVerificationAt(sess *session) int64 {
	switch s.mode {
	case config.AuthOIDC:
		return sess.VerifiedAt
	case config.AuthLocal:
		return sess.At
	default:
		return 0
	}
}

func settingsVerifiedAt(ctx context.Context) int64 {
	at, _ := ctx.Value(settingsVerificationKey{}).(int64)
	return at
}

func freshPasskeyAuth(at int64, now time.Time) bool {
	return at > 0 && passkeygrant.Verified(&passkeygrant.Claims{AuthTime: at, IssuedAt: now.Unix()})
}

func recentPasskeySignInRequired(w http.ResponseWriter) {
	writeJSON(w, http.StatusPreconditionRequired, map[string]string{
		errKey: "Sign in again before saving this passkey permission.",
		"code": "recent_sign_in_required",
	})
}

func (s *Server) settingsPasskeyWrite(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != s.origin {
			s.crossOrigin(w)
			return
		}
		next(w, r)
	}
}

func (s *Server) handleGrantSelectedPasskey(w http.ResponseWriter, r *http.Request) {
	grants, ok := s.passkeyGrants.(hub.SelectedPasskeyGrants)
	if !ok {
		s.selectedPasskeyError(w, hub.ErrSelectedPasskeysUnsupported)
		return
	}
	at := settingsVerifiedAt(r.Context())
	if !freshPasskeyAuth(at, time.Now()) {
		recentPasskeySignInRequired(w)
		return
	}
	var req hub.SelectedPasskeyRequest
	if !decodeSelectedPasskey(w, r, &req) {
		return
	}
	ctx := hub.WithPasskeySettingsAuth(r.Context(), at)
	grant, err := grants.GrantSelectedPasskey(ctx, userFrom(r), r.PathValue("device"), req, s.passkeyTargets)
	if err != nil {
		s.selectedPasskeyError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, struct {
		Grant hub.PasskeyGrant `json:"grant"`
	}{Grant: grant})
}

func (s *Server) handleRevokeSelectedPasskey(w http.ResponseWriter, r *http.Request, origin, grantID string) {
	grants, ok := s.passkeyGrants.(hub.SelectedPasskeyGrants)
	if !ok {
		s.selectedPasskeyError(w, hub.ErrSelectedPasskeysUnsupported)
		return
	}
	ctx := hub.WithPasskeySettingsAuth(r.Context(), 0)
	revoked, err := grants.RevokeSelectedPasskey(ctx, userFrom(r), r.PathValue("device"), r.PathValue("rp"), origin, grantID)
	if err != nil {
		s.selectedPasskeyError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Revoked bool `json:"revoked"`
	}{Revoked: revoked})
}

const maxSelectedPasskeyBody = 1 << 15

func decodeSelectedPasskey(w http.ResponseWriter, r *http.Request, req *hub.SelectedPasskeyRequest) bool {
	if !requireJSON(w, r) {
		return false
	}
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSelectedPasskeyBody))
	d.DisallowUnknownFields()
	if d.Decode(req) != nil || !errors.Is(d.Decode(new(any)), io.EOF) {
		errorJSON(w, http.StatusBadRequest, "bad JSON body")
		return false
	}
	return true
}

func (s *Server) selectedPasskeyError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, hub.ErrPasskeyRecentSignIn):
		recentPasskeySignInRequired(w)
	case errors.Is(err, hub.ErrSelectedPasskeysUnsupported), errors.Is(err, hub.ErrLoginGrantsUnsupported):
		errorJSON(w, http.StatusNotImplemented, "This computer does not support selected passkey permissions. Update Talaria and its Firefox extension.")
	case errors.Is(err, hub.ErrPasskeyLocked):
		errorJSON(w, http.StatusConflict, "Unlock passkeys in Firefox on this computer, then try again.")
	case errors.Is(err, hub.ErrPasskeySelection):
		errorJSON(w, http.StatusConflict, "That confirmed passkey is no longer available for this exact site.")
	case errors.Is(err, hub.ErrPasskeyTargetsUnavailable):
		errorJSON(w, http.StatusServiceUnavailable, "Couldn't check the jobs and chats on this computer. Try again.")
	case errors.Is(err, hub.ErrPasskeyGrantUnconfirmed):
		errorJSON(w, http.StatusBadGateway, "Couldn't confirm the permission change on the computer. Refresh permissions before trying again.")
	default:
		s.fail(w, err)
	}
}
