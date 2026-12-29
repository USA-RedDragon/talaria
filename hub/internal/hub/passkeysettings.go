package hub

import (
	"context"
	"errors"

	"github.com/USA-RedDragon/talaria/passkeygrant"
)

var (
	ErrSelectedPasskeysUnsupported = errors.New("selected passkey permissions are unsupported")
	ErrPasskeyRecentSignIn         = errors.New("recent sign-in required")
	ErrPasskeyLocked               = errors.New("passkeys are locked")
	ErrPasskeySelection            = errors.New("selected passkey is unavailable")
	ErrPasskeyTargetsUnavailable   = errors.New("selectable passkey jobs and chats are unavailable")
	ErrPasskeyGrantUnconfirmed     = errors.New("the computer did not confirm the passkey permission change")
)

type PasskeyTargetRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type SelectedPasskeyRequest struct {
	Origin    string             `json:"origin"`
	Selection string             `json:"selection"`
	Targets   []PasskeyTargetRef `json:"targets"`
}

type PasskeyTargetLookup func(ctx context.Context, user, deviceID string) ([]passkeygrant.Target, error)

type SelectedPasskeyGrants interface {
	GrantSelectedPasskey(ctx context.Context, user, deviceID string, req SelectedPasskeyRequest, lookup PasskeyTargetLookup) (PasskeyGrant, error)
	RevokeSelectedPasskey(ctx context.Context, user, deviceID, rpID, origin, grantID string) (bool, error)
}

type passkeySettingsAuthKey struct{}

func WithPasskeySettingsAuth(ctx context.Context, verifiedAt int64) context.Context {
	return context.WithValue(ctx, passkeySettingsAuthKey{}, verifiedAt)
}

func PasskeySettingsAuth(ctx context.Context) (int64, bool) {
	at, ok := ctx.Value(passkeySettingsAuthKey{}).(int64)
	return at, ok
}
