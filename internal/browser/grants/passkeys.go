package grants

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/USA-RedDragon/talaria/passkeygrant"
)

// PasskeyFileName is the passkey grant store's file name in the state
// directory.
const PasskeyFileName = "passkey-grants.json"

// PasskeyAuditFileName is the passkey audit log's file name.
const PasskeyAuditFileName = "passkey-audit.json" //nolint:gosec // a file name, not a credential

// maxPasskeyAudit is how many audit records the log keeps.
const maxPasskeyAudit = 200

// PasskeyGrant is one site the user allowed passkey ceremonies on: the
// exact (rp_id, origin) pair of a hub-signed passkey grant.
type PasskeyGrant struct {
	RpID   string `json:"rp_id"`
	Origin string `json:"origin"`
	Scope  string `json:"scope"`
	// ApprovalID is the grant's nonce: the id its approval is known by.
	ApprovalID string `json:"approval_id"`
	// Verified reports whether the approval carried a fresh Authentik
	// sign-in, so ceremonies under it may set the user-verified flag.
	Verified bool `json:"verified"`
	// AuthTime is the approval's Authentik sign-in time (unix seconds, 0
	// when unverified). Audit only; Verified is decided at add time.
	AuthTime  int64  `json:"auth_time"`
	GrantedAt int64  `json:"granted_at"`
	SessionID string `json:"session_id,omitempty"`
	ChatTitle string `json:"chat_title,omitempty"`
	JobID     string `json:"job_id,omitempty"`
	Via       string `json:"via"`
	User      string `json:"user"`
	LastUsed  int64  `json:"last_used"`
	// ExpiresAt is set for a once grant and a session grant only.
	ExpiresAt int64 `json:"expires_at,omitempty"`
}

// For reports whether the grant holds for the caller: a session grant only
// for its own chat, a job grant only for its own job, any other grant for
// every caller.
func (g PasskeyGrant) For(c Who) bool {
	switch g.Scope {
	case passkeygrant.ScopeSession:
		return slices.Contains(c.Sessions, g.SessionID)
	case passkeygrant.ScopeJob:
		return c.JobID != "" && c.JobID == g.JobID
	}
	return true
}

// PasskeyAudit is one audit record of a passkey grant life cycle event or a
// ceremony. It never carries key material, credential ids, user handles or
// challenges.
type PasskeyAudit struct {
	Time   int64  `json:"time"` // unix milliseconds
	Op     string `json:"op"`   // "create" or "get", or "" for a life cycle event
	Site   string `json:"site"` // the relying party id
	Origin string `json:"origin,omitempty"`
	// Grant is the approval id (nonce) of the grant used, "" when none.
	Grant    string `json:"grant,omitempty"`
	Scope    string `json:"scope,omitempty"`
	AuthTime int64  `json:"auth_time,omitempty"` // unix seconds, 0 = not verified
	UP       bool   `json:"up"`
	UV       bool   `json:"uv"`
	// Mode names how the ceremony ran; it is pre-approved and unattended.
	Mode   string `json:"mode,omitempty"`
	Result string `json:"result"`
	// Action names what caused the record: "Pre-approval", "Chat request",
	// "Scheduled job", "Sign-in", "Settings" or "Locked".
	Action string `json:"action,omitempty"`
	// Account is the site account the credential was registered for, as
	// the site sent it; never a user handle.
	Account string `json:"account,omitempty"`
}

// passkeyState is the grant file's content.
type passkeyState struct {
	Grants []PasskeyGrant `json:"grants"`
	// Nonces maps the nonce of every grant this device took to the time
	// (unix seconds) after which the grant would no longer verify, so a
	// replayed grant is refused for as long as it could still verify.
	Nonces map[string]int64 `json:"nonces"`
}

// PasskeyStore keeps passkey grants and their audit log on disk, the same
// way the sign-in grant store does: mode 0600, atomic temp-file writes.
type PasskeyStore struct {
	path  string
	audit string
	now   func() time.Time

	mu    sync.Mutex
	st    passkeyState
	logMu sync.Mutex
	recs  []PasskeyAudit
}

// OpenPasskeyStore reads the store at path and its audit log beside it. A
// missing file is an empty store; a file that does not parse is an error
// rather than silently dropping grants.
func OpenPasskeyStore(path string, now func() time.Time) (*PasskeyStore, error) {
	if now == nil {
		now = time.Now
	}
	s := &PasskeyStore{path: path, audit: filepath.Join(filepath.Dir(path), PasskeyAuditFileName), now: now,
		st: passkeyState{Nonces: map[string]int64{}}}
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(data, &s.st); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if s.st.Nonces == nil {
			s.st.Nonces = map[string]int64{}
		}
	}
	if data, err := os.ReadFile(s.audit); err == nil {
		_ = json.Unmarshal(data, &s.recs) // a damaged log starts empty, not broken
	}
	s.prune(&s.st)
	return s, nil
}

// prune drops expired once and session grants and nonces that can no longer
// verify. Call with mu held.
func (s *PasskeyStore) prune(st *passkeyState) {
	now := s.now().Unix()
	st.Grants = slices.DeleteFunc(st.Grants, func(g PasskeyGrant) bool {
		return (g.Scope == passkeygrant.ScopeOnce || g.Scope == passkeygrant.ScopeSession) && g.ExpiresAt <= now
	})
	for n, exp := range st.Nonces {
		if exp < now {
			delete(st.Nonces, n)
		}
	}
}

func (s *PasskeyStore) mutate(fn func(*passkeyState) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.st
	next.Grants = slices.Clone(s.st.Grants)
	next.Nonces = cloneMap(s.st.Nonces)
	s.prune(&next)
	if err := fn(&next); err != nil {
		return err
	}
	if err := s.write(s.path, next); err != nil {
		return err
	}
	s.st = next
	return nil
}

func (s *PasskeyStore) write(path string, st passkeyState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// Add stores the grant c describes, which the caller verified, and remembers
// its nonce. A session or job grant replaces the same chat's or job's grant
// on the site; a device grant replaces the site's other standing grants. The
// ApprovalID is the nonce; Verified mirrors passkeygrant.Verified at grant
// time.
func (s *PasskeyStore) Add(c *passkeygrant.Claims) (PasskeyGrant, error) {
	now := s.now()
	g := PasskeyGrant{RpID: c.RpID, Origin: c.Origin, Scope: c.Scope, ApprovalID: c.Nonce,
		Verified: passkeygrant.Verified(c), AuthTime: c.AuthTime, GrantedAt: now.Unix(),
		SessionID: c.SessionID, ChatTitle: c.ChatTitle, JobID: c.JobID, Via: c.Via, User: c.Sub}
	switch c.Scope {
	case passkeygrant.ScopeOnce:
		g.ExpiresAt = now.Add(passkeygrant.OnceLifetime).Unix()
	case passkeygrant.ScopeSession:
		g.ExpiresAt = now.Add(passkeygrant.SessionLifetime).Unix()
	}
	var out PasskeyGrant
	err := s.mutate(func(st *passkeyState) error {
		if c.Nonce == "" {
			return fmt.Errorf("a passkey grant needs a nonce")
		}
		if _, used := st.Nonces[c.Nonce]; used {
			return ErrNonceUsed
		}
		st.Nonces[c.Nonce] = c.Expires + int64(passkeygrant.ClockSkew/time.Second) + 1
		// Replace the same site's grant of the same kind: a second card for
		// the same chat or job refreshes it, a new device grant supersedes
		// the old one. Once grants stack.
		if c.Scope != passkeygrant.ScopeOnce {
			for i, old := range st.Grants {
				if old.RpID == g.RpID && old.Origin == g.Origin && old.Scope == g.Scope &&
					old.SessionID == g.SessionID && old.JobID == g.JobID {
					g.LastUsed = old.LastUsed
					st.Grants[i] = g
					out = g
					return nil
				}
			}
		}
		st.Grants = append(st.Grants, g)
		out = g
		return nil
	})
	return out, err
}

// Grants returns the unexpired grants, sorted by site.
func (s *PasskeyStore) Grants() []PasskeyGrant {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := passkeyState{Grants: slices.Clone(s.st.Grants), Nonces: cloneMap(s.st.Nonces)}
	s.prune(&next)
	out := next.Grants
	slices.SortFunc(out, func(a, b PasskeyGrant) int {
		if c := strings.Compare(a.RpID, b.RpID); c != 0 {
			return c
		}
		return strings.Compare(a.Origin, b.Origin)
	})
	if out == nil {
		out = []PasskeyGrant{}
	}
	return out
}

// passkeyRank orders scopes for Consume: a standing grant beats a chat's,
// which beats a job's, which beats a one-shot.
func passkeyRank(scope string) int {
	switch scope {
	case passkeygrant.ScopeDevice:
		return 4
	case passkeygrant.ScopeSession:
		return 3
	case passkeygrant.ScopeJob:
		return 2
	}
	return 1
}

// Consume picks the best grant for the site that holds for the caller, marks
// it used and consumes a once grant atomically: a second ceremony for the
// same once grant finds nothing. A session grant's life is extended by
// SessionLifetime.
func (s *PasskeyStore) Consume(rpID, origin string, caller Who) (PasskeyGrant, bool, error) {
	var out PasskeyGrant
	found := false
	err := s.mutate(func(st *passkeyState) error {
		best, pick := -1, 0
		for i, g := range st.Grants {
			if g.RpID == rpID && g.Origin == origin && g.For(caller) && (!found || passkeyRank(g.Scope) > pick) {
				best, pick, found = i, passkeyRank(g.Scope), true
			}
		}
		if !found {
			return nil
		}
		g := st.Grants[best]
		now := s.now()
		g.LastUsed = now.Unix()
		switch g.Scope {
		case passkeygrant.ScopeOnce:
			st.Grants = slices.Delete(st.Grants, best, best+1)
		case passkeygrant.ScopeSession:
			g.ExpiresAt = now.Add(passkeygrant.SessionLifetime).Unix()
			st.Grants[best] = g
		default:
			st.Grants[best] = g
		}
		out = g
		return nil
	})
	if err != nil || !found {
		return PasskeyGrant{}, false, err
	}
	return out, true, nil
}

// Revoke removes the grants for the site: only the session grant of
// sessionID or the job grant of jobID when one is named, every grant of the
// site when neither is. It reports whether there was one.
func (s *PasskeyStore) Revoke(rpID, origin, sessionID, jobID string) (bool, error) {
	found := false
	err := s.mutate(func(st *passkeyState) error {
		before := len(st.Grants)
		st.Grants = slices.DeleteFunc(st.Grants, func(g PasskeyGrant) bool {
			if g.RpID != rpID || g.Origin != origin {
				return false
			}
			if sessionID != "" || jobID != "" {
				return g.Scope == passkeygrant.ScopeSession && sessionID != "" && g.SessionID == sessionID ||
					g.Scope == passkeygrant.ScopeJob && jobID != "" && g.JobID == jobID
			}
			return true
		})
		found = len(st.Grants) != before
		if !found {
			return errNoChange
		}
		return nil
	})
	if errors.Is(err, errNoChange) {
		return false, nil
	}
	return found, err
}

// Audit appends a record to the audit log, newest first, capped at
// maxPasskeyAudit records. The log is written best effort: a ceremony never
// fails because its audit record could not be kept.
func (s *PasskeyStore) Audit(a PasskeyAudit) {
	if a.Time == 0 {
		a.Time = s.now().UnixMilli()
	}
	s.logMu.Lock()
	defer s.logMu.Unlock()
	s.recs = append([]PasskeyAudit{a}, s.recs...)
	if len(s.recs) > maxPasskeyAudit {
		s.recs = s.recs[:maxPasskeyAudit]
	}
	data, err := json.MarshalIndent(s.recs, "", "  ")
	if err != nil {
		return
	}
	dir := filepath.Dir(s.audit)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	f, err := os.CreateTemp(dir, PasskeyAuditFileName+".*")
	if err != nil {
		return
	}
	tmp := f.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	if f.Chmod(0o600) != nil {
		_ = f.Close()
		return
	}
	if _, err := f.Write(data); err == nil && f.Sync() == nil && f.Close() == nil && os.Rename(tmp, s.audit) == nil {
		ok = true
	}
	if !ok {
		_ = f.Close()
	}
}

// AuditLog returns the audit records, newest first.
func (s *PasskeyStore) AuditLog() []PasskeyAudit {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	out := slices.Clone(s.recs)
	if out == nil {
		out = []PasskeyAudit{}
	}
	return out
}
