package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/USA-RedDragon/talaria/hub/internal/agentcfg"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
)

// SkillShareStore keeps the skills users share with each other. *store.Store
// is one.
type SkillShareStore interface {
	AddSkillShare(ctx context.Context, sh store.SkillShare) (string, error)
	SkillShares(ctx context.Context, user string) ([]store.SkillShare, error)
	SkillShare(ctx context.Context, id, user string) (store.SkillShare, bool, error)
	DeleteSkillShare(ctx context.Context, id, user string) (bool, error)
}

const (
	maxShareNote  = 500
	msgNoShare    = "That share is gone."
	msgBlocked    = "The safety check found a problem, so this skill cannot be installed."
	msgNoSharing  = "This hub cannot share skills."
	msgNoRecipent = "Choose a person on this hub who can install skills."
)

// safeFilename turns a skill name into a file name part that no header or
// path can misread.
var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// skillRoutes are the skill routes of Settings > Skills and tools, and the
// routes of skills shared between users.
func (s *Server) skillRoutes(mux *http.ServeMux, base string, admin func(http.HandlerFunc) http.Handler) {
	mux.Handle("GET "+base+"/skills/{name}", admin(s.handleSkillDetail))
	mux.Handle("GET "+base+"/skills/{name}/file", admin(s.handleSkillFile))
	mux.Handle("POST "+base+"/skills/validate", admin(s.handleValidateSkill))
	mux.Handle("POST "+base+"/skills", admin(s.handleCreateSkill))
	mux.Handle("PUT "+base+"/skills/{name}/content", admin(s.handleSaveSkillContent))
	mux.Handle("GET "+base+"/skills/{name}/export", admin(s.handleExportSkill))
	mux.Handle("POST "+base+"/skills/import/preview", admin(s.handlePreviewImport))
	mux.Handle("POST "+base+"/skills/import/install", admin(s.handleInstallImport))
	mux.Handle("POST "+base+"/skills/import/discard", admin(s.handleDiscardImport))
	mux.Handle("POST "+base+"/skills/draft", admin(s.handleDraftSkill))
	mux.Handle("POST "+base+"/skills/{name}/share", admin(s.handleShareSkill))
	mux.Handle("GET /api/skill-shares/recipients", s.api(s.handleShareRecipients))
	mux.Handle("GET /api/skill-shares", s.api(s.handleSkillShares))
	mux.Handle("POST /api/skill-shares/{id}/preview", s.api(s.handleSharePreview))
	mux.Handle("POST /api/skill-shares/{id}/accept", s.api(s.handleShareAccept))
	mux.Handle("POST /api/skill-shares/{id}/decline", s.api(s.handleShareDecline))
}

func (s *Server) handleSkillDetail(w http.ResponseWriter, r *http.Request) {
	ctx, user, backend := r.Context(), userFrom(r), r.PathValue("backend")
	v, err := s.agent.SkillDetail(ctx, user, backend, r.PathValue("name"), r.URL.Query().Get("project"))
	s.agentJSON(w, v, err)
}

func (s *Server) handleSkillFile(w http.ResponseWriter, r *http.Request) {
	ctx, user, backend := r.Context(), userFrom(r), r.PathValue("backend")
	q := r.URL.Query()
	v, err := s.agent.SkillFile(ctx, user, backend, r.PathValue("name"), q.Get("path"), q.Get("project"))
	s.agentJSON(w, v, err)
}

func (s *Server) handleValidateSkill(w http.ResponseWriter, r *http.Request) {
	var b agentcfg.ValidateRequest
	if !decode(w, r, &b) {
		return
	}
	ctx, user, backend := r.Context(), userFrom(r), r.PathValue("backend")
	v, err := s.agent.ValidateSkill(ctx, user, backend, b)
	s.agentJSON(w, v, err)
}

func (s *Server) handleCreateSkill(w http.ResponseWriter, r *http.Request) {
	var b agentcfg.CreateRequest
	if !decode(w, r, &b) {
		return
	}
	ctx, user, backend := r.Context(), userFrom(r), r.PathValue("backend")
	applied, err := s.agent.CreateSkill(ctx, user, backend, b)
	s.live(w, applied, err)
}

func (s *Server) handleSaveSkillContent(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Content string `json:"content"`
		Project string `json:"project"`
	}
	if !decode(w, r, &b) {
		return
	}
	ctx, user, backend := r.Context(), userFrom(r), r.PathValue("backend")
	applied, err := s.agent.SaveSkillContent(ctx, user, backend, r.PathValue("name"), b.Content, b.Project)
	s.live(w, applied, err)
}

// handleExportSkill answers the skill as a file to download.
func (s *Server) handleExportSkill(w http.ResponseWriter, r *http.Request) {
	ctx, user, backend, name := r.Context(), userFrom(r), r.PathValue("backend"), r.PathValue("name")
	q := r.URL.Query()
	ex, err := s.agent.ExportSkill(ctx, user, backend, name, q.Get("format"), q.Get("project"))
	if err != nil {
		s.agentFail(w, err)
		return
	}
	mime := "application/zip"
	ext := ".zip"
	if ex.Format == agentcfg.FormatSkillMD {
		mime, ext = "text/markdown; charset=utf-8", ".skill.md"
	}
	h := w.Header()
	h.Set("Content-Type", mime)
	h.Set("Content-Disposition", `attachment; filename="`+unsafeName.ReplaceAllString(name, "_")+ext+`"`)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	_, _ = w.Write(ex.Data)
}

// handlePreviewImport takes a skill file as the raw request body.
func (s *Server) handlePreviewImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, agentcfg.MaxSkillUpload)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			errorJSON(w, http.StatusRequestEntityTooLarge, "The file is larger than 10 MB.")
			return
		}
		errorJSON(w, http.StatusBadRequest, "The file could not be read.")
		return
	}
	ctx, user, backend := r.Context(), userFrom(r), r.PathValue("backend")
	v, err := s.agent.PreviewImport(ctx, user, backend, r.URL.Query().Get("filename"), data)
	s.agentJSON(w, v, err)
}

func (s *Server) handleInstallImport(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Token   string `json:"token"`
		Scope   string `json:"scope"`
		Project string `json:"project"`
		Enabled bool   `json:"enabled"`
		// Filename is the previewed file's name, when the hub that
		// previewed it is not the one that installs.
		Filename string `json:"filename"`
	}
	if !decode(w, r, &b) {
		return
	}
	ctx, user, backend := r.Context(), userFrom(r), r.PathValue("backend")
	v, err := s.agent.InstallImport(ctx, user, backend, agentcfg.InstallRequest{Token: b.Token, Scope: b.Scope, Project: b.Project,
		Source: b.Filename, SourceKind: agentcfg.SourceFile, Enabled: b.Enabled})
	s.agentJSON(w, v, err)
}

func (s *Server) handleDiscardImport(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Token string `json:"token"`
	}
	if !decode(w, r, &b) {
		return
	}
	ctx, user, backend := r.Context(), userFrom(r), r.PathValue("backend")
	s.agentJSON(w, map[string]bool{"ok": true}, s.agent.DiscardImport(ctx, user, backend, b.Token))
}

func (s *Server) handleDraftSkill(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Request string `json:"request"`
	}
	if !decode(w, r, &b) {
		return
	}
	ctx, user, backend := r.Context(), userFrom(r), r.PathValue("backend")
	v, err := s.agent.DraftSkill(ctx, user, backend, b.Request)
	s.agentJSON(w, v, err)
}

// ---- sharing ----

// sharingOn answers 404 when the hub cannot share skills.
func (s *Server) sharingOn(w http.ResponseWriter) bool {
	if s.skillShares == nil || s.agent == nil {
		errorJSON(w, http.StatusNotFound, msgNoSharing)
		return false
	}
	return true
}

type recipient struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// skillTargets are the backends user may install a shared skill on, each the
// agent of the person who accepts it. With agent.admins set they are the
// backends it names for the user. Without it, they are every backend the
// user uses: a skill goes in off, scanned and only on a backend of the
// person who chose to accept it, which needs no rights to change the rest of
// the agent.
func (s *Server) skillTargets(ctx context.Context, user string) []string {
	out := []string{}
	if s.agent == nil {
		return out
	}
	if len(s.agentAdmins) > 0 {
		return s.agentAdminBackends(ctx, user)
	}
	bs, err := s.svc.Backends(ctx, user)
	if err != nil {
		return out
	}
	for _, b := range bs {
		out = append(out, b.ID)
	}
	return out
}

// skillRecipients are the other people of this hub who can install a skill
// on a backend, so they can take what they are sent.
func (s *Server) skillRecipients(ctx context.Context, caller string) []recipient {
	labels := map[string]string{}
	for _, name := range s.users {
		labels[name] = name
	}
	if s.accounts != nil {
		if accounts, err := s.accounts.Accounts(ctx); err == nil {
			for _, a := range accounts {
				if a.Disabled {
					delete(labels, a.Name)
					continue
				}
				labels[a.Name] = cmpOr(a.Display, a.Name)
			}
		}
	}
	out := []recipient{}
	for name, label := range labels {
		if name != caller && len(s.skillTargets(ctx, name)) > 0 {
			out = append(out, recipient{Name: name, Label: label})
		}
	}
	slices.SortFunc(out, func(a, b recipient) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (s *Server) handleShareRecipients(w http.ResponseWriter, r *http.Request) {
	if !s.sharingOn(w) {
		return
	}
	writeJSON(w, http.StatusOK, s.skillRecipients(r.Context(), userFrom(r)))
}

func (s *Server) handleShareSkill(w http.ResponseWriter, r *http.Request) {
	if !s.sharingOn(w) {
		return
	}
	var b struct {
		To   string `json:"to"`
		Note string `json:"note"`
	}
	if !decode(w, r, &b) {
		return
	}
	ctx, from, backend, name := r.Context(), userFrom(r), r.PathValue("backend"), r.PathValue("name")
	b.Note = strings.TrimSpace(b.Note)
	switch {
	case b.To == "":
		errorJSON(w, http.StatusBadRequest, "Choose who to share it with.")
		return
	case b.To == from:
		errorJSON(w, http.StatusBadRequest, "You cannot share a skill with yourself.")
		return
	case utf8.RuneCountInString(b.Note) > maxShareNote:
		errorJSON(w, http.StatusBadRequest, "Keep the note under 500 characters.")
		return
	case !slices.ContainsFunc(s.skillRecipients(ctx, from), func(x recipient) bool { return x.Name == b.To }):
		errorJSON(w, http.StatusNotFound, msgNoRecipent)
		return
	}
	ex, err := s.agent.ExportSkill(ctx, from, backend, name, agentcfg.FormatZip, "")
	if err != nil {
		s.agentFail(w, err)
		return
	}
	if len(ex.Data) > agentcfg.MaxSkillUpload {
		errorJSON(w, http.StatusRequestEntityTooLarge, "This skill is larger than 10 MB.")
		return
	}
	info, err := agentcfg.ReadBundle(ex.Data)
	if err != nil {
		errorJSON(w, http.StatusBadGateway, "The agent's export was not understood.")
		return
	}
	id, err := s.skillShares.AddSkillShare(ctx, store.SkillShare{From: from, To: b.To, Name: name, Description: info.Description, Note: b.Note,
		Filename: ex.Filename, Bundle: ex.Data})
	if errors.Is(err, store.ErrTooManySkillShares) {
		errorJSON(w, http.StatusConflict, "This person already has too many shared skills waiting.")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	if n, ok := s.notifier.(interface{ Notify(hub.Notice) }); ok {
		n.Notify(hub.Notice{Kind: hub.NoticeSkillShare, Key: "skill_share:" + id, Users: []string{b.To},
			Detail: from + " shared " + agentcfg.Humanize(name) + ". Open Settings, Skills to review it."})
	}
	writeJSON(w, http.StatusOK, map[string]string{"id": id})
}

type shareView struct {
	ID          string                `json:"id"`
	From        string                `json:"from"`
	Name        string                `json:"name"`
	Label       string                `json:"label"`
	Description string                `json:"description"`
	Note        string                `json:"note"`
	CreatedAt   string                `json:"created_at"`
	Filename    string                `json:"filename"`
	Files       []agentcfg.FileInfo   `json:"files"`
	Scripts     []agentcfg.ScriptInfo `json:"scripts"`
}

func (s *Server) handleSkillShares(w http.ResponseWriter, r *http.Request) {
	if !s.sharingOn(w) {
		return
	}
	list, err := s.skillShares.SkillShares(r.Context(), userFrom(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	out := make([]shareView, 0, len(list))
	for _, sh := range list {
		v := shareView{ID: sh.ID, From: sh.From, Name: sh.Name, Label: agentcfg.Humanize(sh.Name), Description: sh.Description, Note: sh.Note,
			CreatedAt: sh.CreatedAt.UTC().Format(time.RFC3339), Filename: sh.Filename, Files: []agentcfg.FileInfo{}, Scripts: []agentcfg.ScriptInfo{}}
		if info, err := agentcfg.ReadBundle(sh.Bundle); err == nil {
			v.Files, v.Scripts = info.Files, info.Scripts
			if v.Description == "" {
				v.Description = info.Description
			}
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

// recipientShare finds the share for the caller, who must also be able to
// install skills on the backend the request names; it answers the refusal
// itself.
func (s *Server) recipientShare(w http.ResponseWriter, r *http.Request, backend string) (store.SkillShare, bool) {
	if !s.sharingOn(w) {
		return store.SkillShare{}, false
	}
	ctx, user := r.Context(), userFrom(r)
	sh, ok, err := s.skillShares.SkillShare(ctx, r.PathValue("id"), user)
	if err != nil {
		s.fail(w, err)
		return sh, false
	}
	if !ok {
		errorJSON(w, http.StatusNotFound, msgNoShare)
		return sh, false
	}
	if !slices.Contains(s.skillTargets(ctx, user), backend) {
		errorJSON(w, http.StatusForbidden, "You cannot install skills on this agent")
		return sh, false
	}
	return sh, true
}

func (s *Server) handleSharePreview(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Backend string `json:"backend"`
	}
	if !decode(w, r, &b) {
		return
	}
	sh, ok := s.recipientShare(w, r, b.Backend)
	if !ok {
		return
	}
	v, err := s.agent.PreviewImport(r.Context(), userFrom(r), b.Backend, sh.Name+".zip", sh.Bundle)
	s.agentJSON(w, v, err)
}

func (s *Server) handleShareAccept(w http.ResponseWriter, r *http.Request) {
	// No token from the client: what is installed is always the stored
	// share itself, previewed and scanned here.
	var b struct {
		Backend string `json:"backend"`
		Scope   string `json:"scope"`
		Project string `json:"project"`
	}
	if !decode(w, r, &b) {
		return
	}
	sh, ok := s.recipientShare(w, r, b.Backend)
	if !ok {
		return
	}
	ctx, user := r.Context(), userFrom(r)
	p, err := s.agent.PreviewImport(ctx, user, b.Backend, sh.Name+".zip", sh.Bundle)
	if err != nil {
		s.agentFail(w, err)
		return
	}
	if p.Scan.Policy == agentcfg.PolicyBlock {
		_ = s.agent.DiscardImport(ctx, user, b.Backend, p.Token)
		errorJSON(w, http.StatusConflict, msgBlocked)
		return
	}
	// A share is installed off: the person turns it on when they trust it.
	v, err := s.agent.InstallImport(ctx, user, b.Backend, agentcfg.InstallRequest{Token: p.Token, Scope: b.Scope, Project: b.Project,
		Source: sh.From, SourceKind: agentcfg.SourceUser, Enabled: false})
	if err != nil {
		_ = s.agent.DiscardImport(ctx, user, b.Backend, p.Token)
		s.agentFail(w, err)
		return
	}
	if _, err := s.skillShares.DeleteSkillShare(ctx, sh.ID, user); err != nil {
		s.log.Warn("delete an accepted skill share", "error", err.Error())
	}
	writeJSON(w, http.StatusOK, v)
}

func (s *Server) handleShareDecline(w http.ResponseWriter, r *http.Request) {
	if !s.sharingOn(w) {
		return
	}
	ok, err := s.skillShares.DeleteSkillShare(r.Context(), r.PathValue("id"), userFrom(r))
	if err != nil {
		s.fail(w, err)
		return
	}
	if !ok {
		errorJSON(w, http.StatusNotFound, msgNoShare)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
