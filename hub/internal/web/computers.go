package web

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/passkeygrant"
)

// maxPlaces is how many sessions one places request may ask about.
const maxPlaces = 500

const msgNoComputers = "computers are not turned on in this hub"

type computerJSON struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	BackendID   string   `json:"backend_id"`
	BackendName string   `json:"backend_name"`
	Online      bool     `json:"online"`
	Hostname    string   `json:"hostname"`
	OS          string   `json:"os"`
	Home        string   `json:"home,omitempty"`
	Roots       []string `json:"roots"`
	Recent      []string `json:"recent"`
	// Disk is the device's latest report of its fullest file system.
	Disk *diskJSON `json:"disk,omitempty"`
}

type diskJSON struct {
	Free  uint64    `json:"free"`
	Total uint64    `json:"total"`
	Path  string    `json:"path"`
	At    time.Time `json:"at"`
}

func (s *Server) backendName(id string) string {
	if n := s.backendNames[id]; n != "" {
		return n
	}
	return id
}

func (s *Server) handleComputers(w http.ResponseWriter, r *http.Request) {
	if s.computers == nil {
		writeJSON(w, http.StatusOK, []computerJSON{})
		return
	}
	cs, err := s.computers.Computers(r.Context(), userFrom(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	out := make([]computerJSON, 0, len(cs))
	for _, c := range cs {
		j := computerJSON{ID: c.ID, Name: c.Name, BackendID: c.BackendID, BackendName: s.backendName(c.BackendID), Online: c.Online,
			Hostname: c.Hostname, OS: c.OS, Home: c.Home, Roots: c.Roots, Recent: c.Recent}
		if c.Disk != nil {
			j.Disk = &diskJSON{Free: c.Disk.Free, Total: c.Disk.Total, Path: c.Disk.Path, At: c.Disk.At}
		}
		if j.Roots == nil {
			j.Roots = []string{}
		}
		if j.Recent == nil {
			j.Recent = []string{}
		}
		out = append(out, j)
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handleFolders(w http.ResponseWriter, r *http.Request) {
	if s.computers == nil {
		errorJSON(w, http.StatusNotFound, msgNoComputers)
		return
	}
	f, err := s.computers.Folders(r.Context(), userFrom(r), r.PathValue("device"), r.URL.Query().Get("path"))
	if err != nil {
		s.fail(w, err)
		return
	}
	if f.Dirs == nil {
		f.Dirs = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": f.Path, "folders": f.Dirs})
}

type placeJSON struct {
	hub.SessionRef
	Place hub.Place `json:"place"`
}

func (s *Server) handlePlaces(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Sessions []hub.SessionRef `json:"sessions"`
	}
	if !decode(w, r, &body) {
		return
	}
	if len(body.Sessions) > maxPlaces {
		body.Sessions = body.Sessions[:maxPlaces]
	}
	out := []placeJSON{}
	if s.computers != nil {
		for k, p := range s.computers.Places(r.Context(), userFrom(r), body.Sessions) {
			out = append(out, placeJSON{SessionRef: k, Place: p})
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) handlePlace(w http.ResponseWriter, r *http.Request) {
	if s.computers == nil {
		writeJSON(w, http.StatusOK, hub.Place{})
		return
	}
	p, err := s.computers.Place(r.Context(), userFrom(r), r.PathValue("backend"), r.PathValue("session"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleMove(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DeviceID string `json:"device_id"`
		Dir      string `json:"dir"`
	}
	if !decode(w, r, &body) {
		return
	}
	if s.computers == nil {
		errorJSON(w, http.StatusNotFound, msgNoComputers)
		return
	}
	p, err := s.computers.MoveTo(r.Context(), userFrom(r), r.PathValue("backend"), r.PathValue("session"), body.DeviceID, body.Dir)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

func (s *Server) handleRelease(w http.ResponseWriter, r *http.Request) {
	if s.computers == nil {
		errorJSON(w, http.StatusNotFound, msgNoComputers)
		return
	}
	s.done(w, s.computers.Release(r.Context(), userFrom(r), r.PathValue("backend"), r.PathValue("session")))
}

// startOn starts a chat on a computer for handleNewSession.
func (s *Server) startOn(w http.ResponseWriter, r *http.Request, deviceID, dir string) {
	if s.computers == nil {
		errorJSON(w, http.StatusNotFound, msgNoComputers)
		return
	}
	sess, p, err := s.computers.StartOn(r.Context(), userFrom(r), deviceID, dir)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, struct {
		sessionJSON
		Place hub.Place `json:"place"`
	}{toJSON(sess), p})
}

// computerError writes the answer to a computer error, and reports
// whether err was one.
func computerError(w http.ResponseWriter, err error) bool {
	reason := func() string {
		_, msg, _ := strings.Cut(err.Error(), ": ")
		if msg == "" {
			return "The agent did not accept that"
		}
		return strings.ToUpper(msg[:1]) + msg[1:]
	}
	switch {
	case errors.Is(err, hub.ErrUnknownDevice):
		errorJSON(w, http.StatusNotFound, "No such computer. It may have been removed")
	case errors.Is(err, hub.ErrComputerOffline):
		// A move names the computer: "upstairs-pc went offline; try again
		// when it is back". A computer name keeps its own case.
		msg := "That computer is offline. Turn it on and check that talaria runs on it, then try again"
		if _, named, ok := strings.Cut(err.Error(), ": "); ok && strings.HasSuffix(named, hub.WentOfflineSuffix) {
			msg = named
		}
		errorJSON(w, http.StatusConflict, msg)
	case errors.Is(err, hub.ErrLoginGrantsUnsupported):
		errorJSON(w, http.StatusNotImplemented, "That computer's talaria is too old to keep sign-in grants. Update talaria on it")
	case errors.Is(err, hub.ErrLoginGrantRefused):
		errorJSON(w, http.StatusBadRequest, reason())
	case errors.Is(err, hub.ErrFolderRefused):
		errorJSON(w, http.StatusBadRequest, reason())
	case errors.Is(err, hub.ErrCannotMove):
		errorJSON(w, http.StatusConflict, reason())
	case errors.Is(err, hub.ErrOtherBackend):
		errorJSON(w, http.StatusBadRequest, "That computer works with another agent server. Pick a computer of this chat's agent server")
	case errors.Is(err, hub.ErrNotOnComputer):
		errorJSON(w, http.StatusConflict, "This chat is not on a computer")
	case errors.Is(err, hub.ErrInheritedPlace):
		errorJSON(w, http.StatusConflict, "This chat uses the computer of the chat it came from. Move it to a computer to change that")
	default:
		return false
	}
	return true
}

const msgNoLoginGrants = "sign-in grants are not turned on in this hub"

// handleLoginGrants lists what one of the user's computers allows to sign
// in with a saved login.
func (s *Server) handleLoginGrants(w http.ResponseWriter, r *http.Request) {
	if s.loginGrants == nil {
		errorJSON(w, http.StatusNotFound, msgNoLoginGrants)
		return
	}
	l, err := s.loginGrants.LoginGrants(r.Context(), userFrom(r), r.PathValue("device"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, l)
}

// handleRevokeLoginGrant takes back the grant of a site on one of the
// user's computers.
func (s *Server) handleRevokeLoginGrant(w http.ResponseWriter, r *http.Request) {
	if s.loginGrants == nil {
		errorJSON(w, http.StatusNotFound, msgNoLoginGrants)
		return
	}
	revoked, err := s.loginGrants.RevokeLoginGrant(r.Context(), userFrom(r), r.PathValue("device"), r.PathValue("host"), r.URL.Query().Get("post_host"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": revoked})
}

// handlePasskeyGrants lists what one of the user's computers allows with
// passkeys, and its recent activity.
func (s *Server) handlePasskeyGrants(w http.ResponseWriter, r *http.Request) {
	if s.passkeyGrants == nil {
		errorJSON(w, http.StatusNotFound, msgNoComputers)
		return
	}
	user, deviceID := userFrom(r), r.PathValue("device")
	l, err := s.passkeyGrants.PasskeyGrants(r.Context(), user, deviceID)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := struct {
		hub.PasskeyGrantList
		Targets            []passkeygrant.Target `json:"targets"`
		TargetsUnavailable bool                  `json:"targets_unavailable,omitempty"`
	}{PasskeyGrantList: l, Targets: []passkeygrant.Target{}}
	if l.Selectable {
		targets, err := s.passkeyTargets(r.Context(), user, deviceID)
		if err != nil {
			out.TargetsUnavailable = true
		} else if targets != nil {
			out.Targets = targets
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// handleRevokePasskeyGrant takes back the passkey grants of a site on one of
// the user's computers.
func (s *Server) handleRevokePasskeyGrant(w http.ResponseWriter, r *http.Request) {
	if s.passkeyGrants == nil {
		errorJSON(w, http.StatusNotFound, msgNoComputers)
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		errorJSON(w, http.StatusBadRequest, "bad passkey permission query")
		return
	}
	for key, values := range q {
		if (key != "origin" && key != "grant_id") || len(values) != 1 {
			errorJSON(w, http.StatusBadRequest, "bad passkey permission query")
			return
		}
	}
	if ids, exact := q["grant_id"]; exact {
		if ids[0] == "" || q.Get("origin") == "" {
			errorJSON(w, http.StatusBadRequest, "choose one permission for its exact site")
			return
		}
		if r.Header.Get("Origin") != s.origin {
			s.crossOrigin(w)
			return
		}
		s.handleRevokeSelectedPasskey(w, r, q.Get("origin"), ids[0])
		return
	}
	revoked, err := s.passkeyGrants.RevokePasskeyGrant(r.Context(), userFrom(r), r.PathValue("device"),
		r.PathValue("rp"), q.Get("origin"))
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": revoked})
}

// handleOpenPasskeyWindow asks the computer's extension to open its own
// Backups or Delete window for a site's passkey.
func (s *Server) handleOpenPasskeyWindow(w http.ResponseWriter, r *http.Request) {
	if s.passkeyGrants == nil {
		errorJSON(w, http.StatusNotFound, msgNoComputers)
		return
	}
	var body struct {
		Origin string `json:"origin"`
		Window string `json:"window"`
	}
	if !decode(w, r, &body) {
		return
	}
	opened, err := s.passkeyGrants.OpenPasskeyWindow(r.Context(), userFrom(r), r.PathValue("device"),
		r.PathValue("rp"), body.Origin, body.Window)
	if err != nil {
		s.fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"opened": opened})
}

// handlePasskeyVerification tells the passkey card how fresh the user's
// Authentik sign-in is: the sign-in time, and whether a sign-in now would
// verify an approval.
func (s *Server) handlePasskeyVerification(w http.ResponseWriter, r *http.Request) {
	at := hub.AnsweredAt(r.Context())
	now := time.Now()
	writeJSON(w, http.StatusOK, map[string]any{"signed_in_at": at, "fresh": freshPasskeyAuth(at, now),
		"settings_fresh":     freshPasskeyAuth(settingsVerifiedAt(r.Context()), now),
		"settings_supported": s.mode != config.AuthProxy})
}
