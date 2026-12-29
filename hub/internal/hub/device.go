package hub

import (
	"context"
	"errors"
	"time"

	"github.com/USA-RedDragon/talaria/passkeygrant"
)

// Device is a paired talaria client: one computer of one user,
// pinned to one backend at pairing.
type Device struct {
	ID            string
	User          string
	BackendID     string
	Name          string
	Hostname      string
	OS            string
	Arch          string
	ClientVersion string
	CreatedAt     time.Time
	// Paired is false until the device fetched its token.
	Paired     bool
	LastSeenAt time.Time
	LastAddr   string
	// PrevAddr and AddrChangedAt describe the latest change of address
	// the user has not dismissed. AddrChangedAt is zero when there is none.
	PrevAddr      string
	AddrChangedAt time.Time
	// Service is a device from the hub config (backends[].service_devices),
	// such as a sandbox pod. It may use only the exec leg.
	Service bool
	// LastClose is how the device's latest exec leg ended, when no exec leg
	// opened since. Its At is zero otherwise.
	LastClose LegClose
}

// LegClose is how a device leg ended: the WebSocket close code and reason
// the device got, the side that ended it (CloseBy*), and when.
type LegClose struct {
	Code   int
	Reason string
	By     string
	At     time.Time
}

// Sides that end a device leg.
const (
	CloseByDevice  = "device"
	CloseByBackend = "backend"
	CloseByHub     = "hub"
)

// ServiceUser is the assertion sub of service devices, which belong to a
// backend, not a user.
const ServiceUser = "service"

// Sandbox is a service device as a user's device list shows it. Online is
// nil when the backend could not be asked.
type Sandbox struct {
	ID, Name, BackendID string
	Online              *bool
}

// PairingRequest is what a device sends to start pairing, and the address
// it came from.
type PairingRequest struct {
	Name          string
	Hostname      string
	OS            string
	Arch          string
	ClientVersion string
	Addr          string
}

// Pairing is a pending pairing request, found by its user code.
type Pairing struct {
	UserCode string
	PairingRequest
	CreatedAt time.Time
	ExpiresAt time.Time
}

// Pairing poll outcomes, the error codes of RFC 8628 section 3.5, and
// PairApproved.
const (
	PairPending  = "authorization_pending"
	PairSlowDown = "slow_down"
	PairExpired  = "expired_token"
	PairDenied   = "access_denied"
	PairApproved = "approved"
)

// PairPoll is the outcome of one poll. Token and Device are set only for
// PairApproved, which a pairing answers once.
type PairPoll struct {
	Status string
	Token  string
	Device Device
}

// Device store errors.
var (
	ErrNameTaken      = errors.New("device name in use")
	ErrUnknownPairing = errors.New("unknown or expired pairing code")
	ErrUnknownDevice  = errors.New("unknown device")
)

// DeviceStore keeps devices and pairing requests. Only hashes of device
// tokens and device codes are stored.
type DeviceStore interface {
	// StartPairing records a pairing request valid for ttl and returns its
	// secret device code and the user code the user types.
	StartPairing(ctx context.Context, req PairingRequest, ttl time.Duration) (deviceCode, userCode string, err error)
	// PendingPairing finds a pairing waiting for confirmation by its user
	// code, in any case and with or without its dash.
	PendingPairing(ctx context.Context, userCode string) (Pairing, bool, error)
	// ApprovePairing creates the device for user and backendID under name.
	// It fails with ErrUnknownPairing or ErrNameTaken.
	ApprovePairing(ctx context.Context, userCode, user, backendID, name string) (Device, error)
	// DenyPairing declines a pending pairing.
	DenyPairing(ctx context.Context, userCode string) error
	// PollPairing answers a device's poll. A poll sooner than interval
	// after the last one answers PairSlowDown.
	PollPairing(ctx context.Context, deviceCode string, interval time.Duration) (PairPoll, error)
	// DeviceByToken returns the paired, unrevoked device of a token.
	DeviceByToken(ctx context.Context, token string) (Device, bool, error)
	// Device returns an unrevoked device by id.
	Device(ctx context.Context, id string) (Device, bool, error)
	// Devices lists a user's unrevoked devices, oldest first.
	Devices(ctx context.Context, user string) ([]Device, error)
	// RevokeDevice revokes one of user's devices. It reports whether one
	// was revoked.
	RevokeDevice(ctx context.Context, user, id string) (bool, error)
	// SeenDevice records a request from the device at addr. A new address
	// is remembered as a change the user sees until DismissAddressChange.
	SeenDevice(ctx context.Context, id, addr string) error
	// RenameDevice renames one of user's devices. It fails with
	// ErrUnknownDevice or ErrNameTaken.
	RenameDevice(ctx context.Context, user, id, name string) error
	// DismissAddressChange clears the address change note of user's device.
	DismissAddressChange(ctx context.Context, user, id string) error
	// ExecLegOpened records that the exec leg legID of the device opened,
	// and clears its LastClose. legID is unique to the leg.
	ExecLegOpened(ctx context.Context, id, legID string) error
	// DeviceHello records the OS, architecture and talaria version a device
	// sent in its hello, so they follow the client's self-updates. An empty
	// value keeps what is stored.
	DeviceHello(ctx context.Context, id, os, arch, clientVersion string) error
	// ExecLegClosed records how the exec leg legID ended, unless another
	// exec leg of the device opened since.
	ExecLegClosed(ctx context.Context, id, legID string, c LegClose) error
	// CodeFailure records a wrong pairing code typed by user and returns
	// how many they typed within window.
	CodeFailure(ctx context.Context, user string, window time.Duration) (int, error)
	// CodeFailures counts the wrong pairing codes user typed within window.
	CodeFailures(ctx context.Context, user string, window time.Duration) (int, error)
	// UseDeviceDir records that a session started or moved to dir on a
	// device. A device keeps its RecentDirs latest directories.
	UseDeviceDir(ctx context.Context, deviceID, dir string) error
	// DeviceDirs lists a device's recent directories, latest first.
	DeviceDirs(ctx context.Context, deviceID string) ([]string, error)
}

// RecentDirs is how many recent directories the hub keeps per device.
const RecentDirs = 8

// Computer is one of a user's paired computers, as the chat pages offer it
// for a chat to run on. Home and Roots are known only while it is
// online.
type Computer struct {
	ID, Name, BackendID string
	Online              bool
	Hostname, OS        string
	Home                string
	Roots               []string
	// Recent are the latest directories chats started or moved to on it.
	Recent []string
	// Disk is the device's latest report of its fullest file system, nil
	// while it is offline or has sent none.
	Disk *DiskUsage
}

// DiskUsage is a device's report of the free space on the file system
// that holds its home, its command spool or its chat folders and has the
// lowest share free.
type DiskUsage struct {
	// Free and Total are in bytes.
	Free, Total uint64
	// Path is the path that was measured, At when the hub got the report.
	Path string
	At   time.Time
}

// Folder is one directory of a computer and its subdirectories.
type Folder struct {
	Path string
	Dirs []string
}

// Where a session runs its commands and file changes.
const (
	// PlaceComputer is a session bound to a computer.
	PlaceComputer = "computer"
	// PlaceSandbox is a session that was never bound, which the backend
	// runs on its sandbox device.
	PlaceSandbox = "sandbox"
	// PlaceServer is a session that was never bound, which the backend
	// runs on its own server (the plugin's fallback is not the sandbox).
	PlaceServer = "server"
	// PlaceNone is a session that was bound once and is no longer: it
	// runs no commands until it is bound again.
	PlaceNone = "none"
)

// Place says where a session runs its commands and file changes.
type Place struct {
	Kind string `json:"kind"`
	// DeviceID, Name and Dir name the computer or sandbox and the
	// directory on it.
	DeviceID string `json:"device_id,omitempty"`
	Name     string `json:"name,omitempty"`
	Dir      string `json:"dir,omitempty"`
	Online   bool   `json:"online"`
	// Mine is true for one of the user's own computers.
	Mine bool `json:"mine,omitempty"`
	// Inherited is a binding of an earlier part of the chat (a session
	// it was compressed or branched from), which the chat follows.
	Inherited bool `json:"inherited,omitempty"`
}

// SessionRef names one session on one backend.
type SessionRef struct {
	BackendID string `json:"backend_id"`
	SessionID string `json:"session_id"`
}

// Computers lets users run chats on their paired computers. Every method
// checks that user may use the backend and owns the computer.
type Computers interface {
	// Computers lists user's paired computers, not sandboxes.
	Computers(ctx context.Context, user string) ([]Computer, error)
	// Folders lists the subdirectories of path on one of user's
	// computers; "" is the computer's first root.
	Folders(ctx context.Context, user, deviceID, path string) (Folder, error)
	// Places says where each session runs. A session it could not find
	// out about is left out.
	Places(ctx context.Context, user string, sessions []SessionRef) map[SessionRef]Place
	// Place says where one session runs. Kind is "" on a backend without
	// devices.
	Place(ctx context.Context, user, backendID, sessionID string) (Place, error)
	// StartOn starts a session on one of user's computers in dir, bound
	// before any prompt can reach it. "" is the computer's first root.
	StartOn(ctx context.Context, user, deviceID, dir string) (Session, Place, error)
	// MoveTo binds a session to one of user's computers in dir, also when
	// it ran on the sandbox or another of user's computers.
	MoveTo(ctx context.Context, user, backendID, sessionID, deviceID, dir string) (Place, error)
	// Release unbinds a session from user's computer. The session then
	// runs no commands, also not on the sandbox, until it is moved again.
	Release(ctx context.Context, user, backendID, sessionID string) error
	// UseBrowser makes one of user's computers the browser device of a
	// session: the computer whose Firefox the session's browser tools use.
	UseBrowser(ctx context.Context, user, backendID, sessionID, deviceID string) error
}

// WentOfflineSuffix ends the message of an ErrComputerOffline that names
// the computer a move was for: "<name> went offline; try again when it is
// back".
const WentOfflineSuffix = "went offline; try again when it is back"

// Computer errors. ErrFolderRefused and ErrCannotMove wrap a message for
// the user.
var (
	ErrComputerOffline = errors.New("computer offline")
	ErrFolderRefused   = errors.New("folder refused")
	ErrCannotMove      = errors.New("session cannot run on a computer")
	ErrOtherBackend    = errors.New("computer works with another backend")
	ErrNotOnComputer   = errors.New("session is not on a computer")
	ErrInheritedPlace  = errors.New("session follows the computer of the session it came from")
)

// Sign-in grant errors.
var (
	// ErrLoginGrantsUnsupported is a computer whose talaria is too old to
	// keep sign-in grants.
	ErrLoginGrantsUnsupported = errors.New("computer does not keep sign-in grants")
	// ErrLoginGrantRefused is a grant the computer refused. The error wraps
	// its reason.
	ErrLoginGrantRefused = errors.New("sign-in grant refused")
)

// LoginGrantRequest asks the hub to sign a grant for user and send it to the
// computer.
type LoginGrantRequest struct {
	User      string
	BackendID string
	DeviceID  string
	Host      string
	// Method is "" or a sign-in method label.
	Method string
	// Scope is logingrant.ScopeOnce, ScopeSession, ScopeJob or
	// ScopeDevice.
	Scope     string
	SessionID string
	ChatTitle string
	// JobID is the scheduled job of a ScopeJob grant.
	JobID string
	// Via is "web" or "telegram".
	Via string
	// PostHosts are the other sites the login form may send the login to.
	PostHosts []string
}

// LoginGrant is one sign-in grant of a computer, as the device keeps it.
type LoginGrant struct {
	Host      string `json:"host"`
	Method    string `json:"method"`
	Scope     string `json:"scope"`
	GrantedAt int64  `json:"granted_at"`
	SessionID string `json:"session_id"`
	ChatTitle string `json:"chat_title"`
	// JobID is the scheduled job a job grant is for.
	JobID string `json:"job_id,omitempty"`
	Via   string `json:"via"`
	User  string `json:"user"`
	// LastUsed is 0 for a grant that was never used.
	LastUsed  int64 `json:"last_used"`
	ExpiresAt int64 `json:"expires_at,omitempty"`
	// PostHosts are the other sites the login may go to until the grant is
	// revoked. OncePostHosts are allowed for the next sign-in only.
	PostHosts     []string `json:"post_hosts,omitempty"`
	OncePostHosts []string `json:"once_post_hosts,omitempty"`
}

// LoginGrantHost is a site the computer's own config allows.
type LoginGrantHost struct {
	Host   string `json:"host"`
	Method string `json:"method"`
}

// LoginGrantList is what a computer allows.
type LoginGrantList struct {
	DeviceID    string           `json:"device_id"`
	Grants      []LoginGrant     `json:"grants"`
	ConfigHosts []LoginGrantHost `json:"config_hosts"`
}

// LoginGrants signs sign-in grants and keeps them on computers. Every method
// checks that user owns the computer.
type LoginGrants interface {
	// GrantLogin signs a grant and sends it to the computer. It returns
	// only when the computer took it: ErrUnknownDevice for a computer that
	// is not user's (or of another backend), ErrComputerOffline,
	// ErrLoginGrantsUnsupported or ErrLoginGrantRefused otherwise.
	GrantLogin(ctx context.Context, req LoginGrantRequest) error
	// LoginGrants lists what a computer allows.
	LoginGrants(ctx context.Context, user, deviceID string) (LoginGrantList, error)
	// RevokeLoginGrant takes back the grant of a host, or only its post host
	// postHost when that is not empty.
	RevokeLoginGrant(ctx context.Context, user, deviceID, host, postHost string) (bool, error)
	// ComputerName is the hub's name for the computer deviceID on
	// backendID, "" when the hub has no such computer.
	ComputerName(backendID, deviceID string) string
}

// PasskeyGrantRequest asks the hub to sign a passkey grant and send it to the
// computer, after the user answered a passkey card.
type PasskeyGrantRequest struct {
	User      string
	BackendID string
	DeviceID  string
	// RpID and Origin name the exact site: the host of origin and rp_id are
	// the same domain.
	RpID   string
	Origin string
	// Scope is passkeygrant.ScopeOnce, ScopeSession, ScopeJob or
	// ScopeDevice.
	Scope     string
	SessionID string
	ChatTitle string
	// JobID is the scheduled job of a ScopeJob grant.
	JobID string
	// Via is "web" or "telegram".
	Via string
	// AuthTime is the user's Authentik sign-in time (unix seconds) when the
	// approval was verified with a fresh sign-in, 0 when it was not.
	AuthTime int64
}

// PasskeyGrant is one passkey grant of a computer, as the device keeps it.
type PasskeyGrant struct {
	RpID      string `json:"rp_id"`
	Origin    string `json:"origin"`
	Scope     string `json:"scope"`
	GrantedAt int64  `json:"granted_at"`
	SessionID string `json:"session_id"`
	ChatTitle string `json:"chat_title"`
	JobID     string `json:"job_id,omitempty"`
	Via       string `json:"via"`
	User      string `json:"user"`
	LastUsed  int64  `json:"last_used"`
	ExpiresAt int64  `json:"expires_at,omitempty"`
	// ApprovalID names the approval the grant came from.
	ApprovalID string `json:"approval_id"`
	// AuthTime is the approval's verification time (unix seconds, 0 when
	// it was not verified).
	AuthTime int64 `json:"auth_time"`
	// Verified says whether the approval carried a fresh Authentik
	// sign-in, so ceremonies under the grant may set the
	// user-verified flag.
	Verified bool `json:"verified"`
	// Account is the user name or display name the site sent at
	// registration, as the extension keeps it with the credential. The hub
	// joins it from the credential list; "" when no credential is known.
	Account   string                `json:"account,omitempty"`
	Selection string                `json:"selection,omitempty"`
	GrantID   string                `json:"grant_id,omitempty"`
	Targets   []passkeygrant.Target `json:"targets,omitempty"`
}

// PasskeyAudit is one passkey activity record of a computer, as the device
// keeps it. It never carries key material.
type PasskeyAudit struct {
	Time     int64  `json:"time"` // unix milliseconds
	Op       string `json:"op,omitempty"`
	Site     string `json:"site"`
	Origin   string `json:"origin,omitempty"`
	Grant    string `json:"grant,omitempty"`
	Scope    string `json:"scope,omitempty"`
	AuthTime int64  `json:"auth_time,omitempty"`
	UP       bool   `json:"up,omitempty"`
	UV       bool   `json:"uv,omitempty"`
	Mode     string `json:"mode,omitempty"`
	Result   string `json:"result"`
	Action   string `json:"action,omitempty"`
	// Account is the site's account, joined from the credential list.
	Account string                `json:"account,omitempty"`
	Targets []passkeygrant.Target `json:"targets,omitempty"`
	User    string                `json:"user,omitempty"`
}

// PasskeyCred is what the extension reports of one credential it holds:
// metadata only, never key material, credential ids or user handles.
type PasskeyCred struct {
	RpID   string `json:"rp_id"`
	Origin string `json:"origin"`
	// RpName is the relying party name the site sent in the create options
	// (rp.name, "IBM w3id"); "" when it sent none.
	RpName string `json:"rp_name,omitempty"`
	// Account is the user name or display name the site sent at registration.
	Account string `json:"account"`
	// Created and LastBackup are unix seconds; LastBackup is 0 when the
	// credential was never backed up.
	Created    int64 `json:"created"`
	LastBackup int64 `json:"last_backup"`
	// Sync is "synced", "pending", "off" or "none"; LastSync is unix seconds.
	Sync     string `json:"sync"`
	LastSync int64  `json:"last_sync"`
	// Staged is true until the site confirms the credential is listed.
	Staged    bool   `json:"staged,omitempty"`
	Selection string `json:"selection,omitempty"`
}

// PasskeyWindows are the extension windows the hub may ask a computer to open.
func PasskeyWindows() []string { return []string{"backups", "delete"} }

// PasskeyGrantList is what a computer allows with passkeys, and its recent
// passkey activity.
type PasskeyGrantList struct {
	DeviceID   string         `json:"device_id"`
	Grants     []PasskeyGrant `json:"grants"`
	Audit      []PasskeyAudit `json:"audit"`
	Creds      []PasskeyCred  `json:"creds"`
	Locked     bool           `json:"locked"`
	Selectable bool           `json:"selectable"`
}

// PasskeyGrants signs passkey grants and keeps them on computers. Every
// method checks that user owns the computer.
type PasskeyGrants interface {
	// GrantPasskey signs a passkey grant and sends it to the computer. It
	// returns only when the computer took it: ErrUnknownDevice,
	// ErrComputerOffline, ErrLoginGrantsUnsupported or ErrLoginGrantRefused.
	GrantPasskey(ctx context.Context, req PasskeyGrantRequest) error
	// PasskeyGrants lists what a computer allows with passkeys and its
	// recent activity.
	PasskeyGrants(ctx context.Context, user, deviceID string) (PasskeyGrantList, error)
	// RevokePasskeyGrant takes back every grant of the site.
	RevokePasskeyGrant(ctx context.Context, user, deviceID, rpID, origin string) (bool, error)
	// OpenPasskeyWindow asks the computer's extension to open its own
	// Backups or Delete window for the site's passkey (one of
	// PasskeyWindows). The hub never touches a key.
	OpenPasskeyWindow(ctx context.Context, user, deviceID, rpID, origin, window string) (bool, error)
	// ComputerName is the hub's name for the computer deviceID on
	// backendID, "" when the hub has no such computer.
	ComputerName(backendID, deviceID string) string
}
