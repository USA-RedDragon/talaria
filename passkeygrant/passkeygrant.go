// Package passkeygrant signs and verifies passkey grants: the hub's signed
// statement that the user allowed Talaria's extension-held passkey to answer
// WebAuthn ceremonies on one site of one computer. The device stores a grant
// only when its signature verifies with the hub's public key, so neither the
// agent nor the device plugin can allow a site.
package passkeygrant

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Prefix starts every encoded grant and names its format version. It differs
// from the sign-in grant's and the device assertion's, so one can never pass
// for the other.
const Prefix = "pk1."

// Type is the value of the typ field.
const Type = "talaria-passkey-grant"

const ViaSettings = "settings"

// Scopes of a grant.
const (
	// ScopeOnce allows one ceremony, within OnceLifetime.
	ScopeOnce = "once"
	// ScopeDevice allows ceremonies on that computer for the site until the
	// user revokes the grant.
	ScopeDevice = "device"
	// ScopeSession allows ceremonies for the chat named by SessionID (and
	// its subagents) until the user revokes the grant or SessionLifetime
	// passes without a ceremony.
	ScopeSession = "session"
	// ScopeJob allows ceremonies for the scheduled job named by JobID, in
	// every run of it, until the user revokes the grant.
	ScopeJob      = "job"
	ScopeSelected = "selected"
)

const (
	TargetJob  = "job"
	TargetChat = "chat"
)

type Target struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	Schedule string `json:"schedule,omitempty"`
}

// AuthFreshWindow is how long before the grant's creation a sign-in with
// Authentik still counts as the user's fresh verification, so ceremonies
// under the grant may set the WebAuthn user-verified flag.
const AuthFreshWindow = 5 * time.Minute

// SessionLifetime is how long a session grant stays usable after it arrived
// or was last used.
const SessionLifetime = 30 * 24 * time.Hour

// MaxDelivery is the longest allowed exp - iat: the device must receive the
// grant within this time after the hub signed it.
const MaxDelivery = 5 * time.Minute

// OnceLifetime is how long a once grant stays usable after it arrived.
const OnceLifetime = 10 * time.Minute

// ClockSkew is the clock difference a verifier tolerates on iat and exp.
const ClockSkew = 30 * time.Second

// MaxEncodedLen is the longest encoded grant a verifier reads.
const MaxEncodedLen = 4096

// MaxTitleLen is the longest chat title a grant carries.
const MaxTitleLen = 120

// Errors returned by Verify.
var (
	ErrMalformed = errors.New("malformed passkey grant")
	ErrSignature = errors.New("passkey grant signature does not verify")
	ErrClaims    = errors.New("passkey grant claims refused")
	ErrExpired   = errors.New("passkey grant expired or not yet valid")
	ErrNoKeys    = errors.New("no hub public key")
)

var (
	deviceIDPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	jobIDPattern     = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	chatIDPattern    = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)
	selectionPattern = regexp.MustCompile(`^v1\.[A-Za-z0-9_-]{43}$`)
	noncePattern     = regexp.MustCompile(`^[A-Za-z0-9_-]{22,128}$`)
	hostLabel        = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
)

// Claims is the signed payload.
type Claims struct {
	Typ string `json:"typ"`
	Sub string `json:"sub"`
	// DeviceID, RpID and Origin name the computer and the exact site the
	// grant covers: host of origin and rp_id are the same domain.
	DeviceID string `json:"device_id"`
	RpID     string `json:"rp_id"`
	// Origin is the exact https origin whose pages may ask; loopback http
	// origins are allowed only by the test-only AllowLoopbackOrigin option.
	Origin string `json:"origin"`
	Scope  string `json:"scope"`
	// SessionID and ChatTitle name the chat whose card the user answered.
	SessionID string `json:"session_id,omitempty"`
	ChatTitle string `json:"chat_title,omitempty"`
	// JobID is the scheduled job a job grant is for.
	JobID string `json:"job_id,omitempty"`
	// Via is where the user answered: web or telegram.
	Via string `json:"via,omitempty"`
	// AuthTime is when the user signed in with Authentik (unix seconds),
	// 0 when the approval is not verified. Verified reports whether it was
	// fresh at the grant's creation.
	AuthTime  int64    `json:"auth_time,omitempty"`
	IssuedAt  int64    `json:"iat"`
	Expires   int64    `json:"exp"`
	Nonce     string   `json:"nonce"`
	Selection string   `json:"selection,omitempty"`
	Account   string   `json:"account,omitempty"`
	Targets   []Target `json:"targets,omitempty"`
}

// Option changes how claims are checked. The only option is
// AllowLoopbackOrigin, which exists for tests against a local relying party
// and must never reach a production signer or verifier.
type Option struct {
	allowLoopback bool
}

// AllowLoopbackOrigin lets the origin be an http loopback origin
// (http://localhost or http://127.0.0.1, with any port), for the local
// relying party of tests. Everything else still needs https.
func AllowLoopbackOrigin() Option { return Option{allowLoopback: true} }

// ValidRpID reports whether rp is a lower-case DNS host name with at least
// two labels, as a relying party id takes: no port, no IP address literal,
// no trailing dot. The loopback names of tests (localhost, 127.0.0.1) are
// not valid; checkClaims allows them only with AllowLoopbackOrigin.
func ValidRpID(rp string) bool {
	if len(rp) > 253 || !strings.Contains(rp, ".") {
		return false
	}
	labels := strings.Split(rp, ".")
	for _, l := range labels {
		if !hostLabel.MatchString(l) {
			return false
		}
	}
	last := labels[len(labels)-1]
	if hex, ok := strings.CutPrefix(last, "0x"); ok && strings.Trim(hex, "0123456789abcdef") == "" {
		return false
	}
	return strings.Trim(last, "0123456789") != ""
}

// ValidOrigin reports whether origin is exactly an origin: "https://host"
// or "https://host:port" with a valid relying party id, and nothing else.
// With allowLoopback, "http://localhost[:port]" and "http://127.0.0.1[:port]"
// are also accepted.
func ValidOrigin(origin string, allowLoopback bool) bool {
	u, err := url.Parse(origin)
	if err != nil || u == nil {
		return false
	}
	host := u.Hostname()
	switch u.Scheme {
	case "https":
		if !ValidRpID(host) {
			return false
		}
		if u.Port() == "443" {
			return false // the origin of an https URL never carries the default port
		}
	case "http":
		if !allowLoopback || (host != "localhost" && host != "127.0.0.1") {
			return false
		}
	default:
		return false
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != port || (u.Scheme == "http" && n == 80) {
			return false
		}
		host += ":" + port
	}
	return origin == u.Scheme+"://"+host
}

func ValidSelection(selection string) bool { return selectionPattern.MatchString(selection) }

// OriginHost returns the host name of origin, or "" when origin is not an
// origin ValidOrigin would take.
func OriginHost(origin string) string {
	u, err := url.Parse(origin)
	if err != nil || u == nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// Verified reports whether the approval the grant carries was verified with a
// fresh Authentik sign-in: auth_time exists and lies within AuthFreshWindow
// of the grant's creation. Only then may a ceremony under it set the
// user-verified flag.
func Verified(c *Claims) bool {
	return c.AuthTime != 0 && c.AuthTime <= c.IssuedAt && c.IssuedAt-c.AuthTime <= int64(AuthFreshWindow/time.Second)
}

// NewNonce returns 16 random bytes, base64url encoded without padding.
func NewNonce() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Sign encodes and signs c. It fills Typ, and Nonce when empty, and checks
// the claims as Verify would.
func Sign(key ed25519.PrivateKey, c Claims, opts ...Option) (string, error) {
	c.Typ = Type
	if c.Nonce == "" {
		c.Nonce = NewNonce()
	}
	if err := checkClaims(&c, opts...); err != nil {
		return "", err
	}
	payload, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	signed := Prefix + base64.RawURLEncoding.EncodeToString(payload)
	if len(signed)+1+base64.RawURLEncoding.EncodedLen(ed25519.SignatureSize) > MaxEncodedLen {
		return "", fmt.Errorf("%w: encoded payload too large", ErrClaims)
	}
	return signed + "." + base64.RawURLEncoding.EncodeToString(ed25519.Sign(key, []byte(signed))), nil
}

// Verify checks encoded with keys at now and returns its claims. It does not
// check the device id or remember nonces; the caller does.
func Verify(keys []ed25519.PublicKey, encoded string, now time.Time, opts ...Option) (*Claims, error) {
	if len(keys) == 0 {
		return nil, ErrNoKeys
	}
	if len(encoded) > MaxEncodedLen || !strings.HasPrefix(encoded, Prefix) {
		return nil, ErrMalformed
	}
	signed, sigText, ok := strings.Cut(strings.TrimPrefix(encoded, Prefix), ".")
	if !ok || strings.Contains(sigText, ".") {
		return nil, ErrMalformed
	}
	payload, err := base64.RawURLEncoding.DecodeString(signed)
	if err != nil {
		return nil, ErrMalformed
	}
	sig, err := base64.RawURLEncoding.DecodeString(sigText)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, ErrMalformed
	}
	msg := []byte(Prefix + signed)
	good := false
	for _, k := range keys {
		if len(k) == ed25519.PublicKeySize && ed25519.Verify(k, msg, sig) {
			good = true
			break
		}
	}
	if !good {
		return nil, ErrSignature
	}
	var c Claims
	if err := json.Unmarshal(payload, &c); err != nil {
		return nil, ErrMalformed
	}
	if err := checkClaims(&c, opts...); err != nil {
		return nil, err
	}
	iat, exp := time.Unix(c.IssuedAt, 0), time.Unix(c.Expires, 0)
	if exp.Before(iat) || exp.Sub(iat) > MaxDelivery || iat.After(now.Add(ClockSkew)) || now.After(exp.Add(ClockSkew)) {
		return nil, ErrExpired
	}
	return &c, nil
}

// validRpID is ValidRpID with the test-only loopback names allowed.
func validRpID(rp string, loopback bool) bool {
	if loopback && (rp == "localhost" || rp == "127.0.0.1") {
		return true
	}
	return ValidRpID(rp)
}

func checkClaims(c *Claims, opts ...Option) error {
	loopback := false
	for _, o := range opts {
		if o.allowLoopback {
			loopback = true
		}
	}
	switch {
	case c.Typ != Type:
		return fmt.Errorf("%w: typ", ErrClaims)
	case c.Sub == "" || len(c.Sub) > 256:
		return fmt.Errorf("%w: sub", ErrClaims)
	case !deviceIDPattern.MatchString(c.DeviceID):
		return fmt.Errorf("%w: device_id", ErrClaims)
	case !validRpID(c.RpID, loopback):
		return fmt.Errorf("%w: rp_id", ErrClaims)
	case !ValidOrigin(c.Origin, loopback):
		return fmt.Errorf("%w: origin", ErrClaims)
	case OriginHost(c.Origin) != c.RpID:
		return fmt.Errorf("%w: origin is not rp_id's site", ErrClaims)
	case !validScope(c.Scope):
		return fmt.Errorf("%w: scope", ErrClaims)
	case c.Scope == ScopeSession && c.SessionID == "":
		return fmt.Errorf("%w: a session grant needs session_id", ErrClaims)
	case c.Scope == ScopeJob && !jobIDPattern.MatchString(c.JobID):
		return fmt.Errorf("%w: a job grant needs a valid job_id", ErrClaims)
	case c.Scope != ScopeJob && c.JobID != "":
		return fmt.Errorf("%w: only a job grant names a job", ErrClaims)
	case len(c.SessionID) > 256 || len(c.ChatTitle) > MaxTitleLen*4 || len(c.Via) > 32:
		return fmt.Errorf("%w: chat", ErrClaims)
	case !noncePattern.MatchString(c.Nonce):
		return fmt.Errorf("%w: nonce", ErrClaims)
	case c.AuthTime < 0 || c.AuthTime > c.IssuedAt:
		return fmt.Errorf("%w: auth_time", ErrClaims)
	}
	if c.Scope == ScopeSelected {
		return checkSelected(c)
	}
	if c.Selection != "" || c.Account != "" || len(c.Targets) != 0 {
		return fmt.Errorf("%w: selection fields require selected scope", ErrClaims)
	}
	return nil
}

func validScope(scope string) bool {
	switch scope {
	case ScopeOnce, ScopeDevice, ScopeSession, ScopeJob, ScopeSelected:
		return true
	}
	return false
}

func checkSelected(c *Claims) error {
	switch {
	case c.Via != ViaSettings || !Verified(c):
		return fmt.Errorf("%w: selected permissions require recent sign-in in Settings", ErrClaims)
	case c.SessionID != "" || c.ChatTitle != "":
		return fmt.Errorf("%w: selected permissions name chats in targets", ErrClaims)
	case !ValidSelection(c.Selection) || strings.TrimSpace(c.Account) == "" || len(c.Account) > 512:
		return fmt.Errorf("%w: selected permissions require a passkey and account", ErrClaims)
	case len(c.Targets) == 0:
		return fmt.Errorf("%w: selected permissions require at least one target", ErrClaims)
	}
	seen := make(map[[2]string]struct{}, len(c.Targets))
	for _, target := range c.Targets {
		switch target.Kind {
		case TargetJob:
			if !jobIDPattern.MatchString(target.ID) {
				return fmt.Errorf("%w: invalid scheduled job", ErrClaims)
			}
		case TargetChat:
			if !chatIDPattern.MatchString(target.ID) || target.Schedule != "" {
				return fmt.Errorf("%w: invalid chat", ErrClaims)
			}
		default:
			return fmt.Errorf("%w: unknown target kind", ErrClaims)
		}
		key := [2]string{target.Kind, target.ID}
		if _, exists := seen[key]; exists || strings.TrimSpace(target.Name) == "" || len(target.Name) > MaxTitleLen*4 {
			return fmt.Errorf("%w: unnamed or repeated target", ErrClaims)
		}
		seen[key] = struct{}{}
	}
	return nil
}
