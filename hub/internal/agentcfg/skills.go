package agentcfg

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Where an imported skill came from (Skill.SourceKind).
const (
	SourceFile = "file"
	SourceUser = "user"
)

// Limits the hub holds the skill routes to, before the agent's own.
const (
	MaxSkillUpload   = 10 << 20
	maxSkillText     = 512 << 10
	maxDraftRequest  = 2000
	maxFilenameLen   = 200
	maxSourceLen     = 200
	maxFilePathLen   = 512
	uploadNameMemory = time.Hour
	uploadNameCap    = 1000
	scopeGlobal      = "global"
	scopeProject     = "project"
	kindFile         = SourceFile
	kindUser         = SourceUser
)

var (
	projectPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	tokenPattern   = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
)

func skillName(name string) error {
	if !namePattern.MatchString(name) {
		return bad("Unknown skill.")
	}
	return nil
}

func projectSlug(project string) error {
	if project != "" && !projectPattern.MatchString(project) {
		return bad("Unknown project.")
	}
	return nil
}

func scopeOf(scope, project string) (string, error) {
	switch scope {
	case "", scopeGlobal:
		if project != "" {
			return "", bad("A project goes with the project scope.")
		}
		return scopeGlobal, projectSlug(project)
	case scopeProject:
		if project == "" {
			return "", bad("Choose the project.")
		}
		return scopeProject, projectSlug(project)
	}
	return "", bad("Unknown scope.")
}

// validFilePath reports whether p is a clean relative path of a skill's
// linked file: no "..", no absolute path, no backslash, nothing odd.
func validFilePath(p string) bool {
	return p != "" && len(p) <= maxFilePathLen && safeRel(p) && utf8.ValidString(p) && !strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == 0x7f })
}

// ValidFilename reports whether name is a plain file name for an upload.
func ValidFilename(name string) bool {
	return name != "" && len(name) <= maxFilenameLen && utf8.ValidString(name) && !strings.ContainsAny(name, "/\\") && name != "." && name != ".." &&
		!strings.ContainsFunc(name, func(r rune) bool { return r < ' ' || r == 0x7f })
}

func scoped(q url.Values, project string) string {
	if project != "" {
		q.Set("project", project)
	}
	return q.Encode()
}

// SkillDetail is one skill with its text and linked files.
type SkillDetail struct {
	Name        string     `json:"name"`
	Label       string     `json:"label,omitempty"`
	Description string     `json:"description"`
	Category    string     `json:"category"`
	Path        string     `json:"path"`
	Provenance  string     `json:"provenance"`
	Source      string     `json:"source"`
	SourceKind  string     `json:"source_kind"`
	Enabled     bool       `json:"enabled"`
	Usage       int        `json:"usage"`
	LastChanged string     `json:"last_changed"`
	Scope       string     `json:"scope"`
	Project     string     `json:"project"`
	Deletable   bool       `json:"deletable"`
	Editable    bool       `json:"editable"`
	Content     string     `json:"content"`
	Files       []FileInfo `json:"files"`
}

// SkillDetail reads one skill, in the global scope or in a project's.
func (s *Service) SkillDetail(ctx context.Context, user, backendID, name, project string) (SkillDetail, error) {
	if err := skillName(name); err != nil {
		return SkillDetail{}, err
	}
	if err := projectSlug(project); err != nil {
		return SkillDetail{}, err
	}
	r, err := s.Requester(ctx, user, backendID)
	if err != nil {
		return SkillDetail{}, err
	}
	d, err := decode[SkillDetail](Call(ctx, r, false, http.MethodGet, "/api/skills/detail?"+scoped(url.Values{fieldName: {name}}, project), nil))
	if err != nil {
		return d, err
	}
	d.Label = Humanize(d.Name)
	if d.Files == nil {
		d.Files = []FileInfo{}
	}
	return d, nil
}

// SkillFileContent is a linked file of a skill.
type SkillFileContent struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Size    int    `json:"size"`
	Binary  bool   `json:"binary"`
	Script  bool   `json:"script"`
	Lang    string `json:"lang"`
}

// SkillFile reads a linked file of a skill.
func (s *Service) SkillFile(ctx context.Context, user, backendID, name, filePath, project string) (SkillFileContent, error) {
	if err := skillName(name); err != nil {
		return SkillFileContent{}, err
	}
	if err := projectSlug(project); err != nil {
		return SkillFileContent{}, err
	}
	if !validFilePath(filePath) {
		return SkillFileContent{}, bad("Unknown file.")
	}
	r, err := s.Requester(ctx, user, backendID)
	if err != nil {
		return SkillFileContent{}, err
	}
	return decode[SkillFileContent](Call(ctx, r, false, http.MethodGet, "/api/skills/file?"+scoped(url.Values{fieldName: {name}, "path": {filePath}}, project), nil))
}

// ValidateRequest is a skill the writer asks the agent to check.
type ValidateRequest struct {
	Name    string `json:"name"`
	Content string `json:"content"`
	Scope   string `json:"scope,omitempty"`
	Project string `json:"project,omitempty"`
	// Editing is the name of the skill being edited: its own name is not
	// taken.
	Editing string `json:"editing,omitempty"`
}

// Check is one line of a validation.
type Check struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

// Validation is the answer to ValidateSkill.
type Validation struct {
	OK          bool    `json:"ok"`
	Name        string  `json:"name"`
	Description string  `json:"description"`
	Checks      []Check `json:"checks"`
}

func (v ValidateRequest) check() (string, error) {
	if err := skillName(v.Name); err != nil {
		return "", bad("Pick a name of lowercase letters, digits and hyphens.")
	}
	if v.Editing != "" {
		if err := skillName(v.Editing); err != nil {
			return "", err
		}
	}
	if len(v.Content) > maxSkillText {
		return "", bad("SKILL.md is too long.")
	}
	return scopeOf(v.Scope, v.Project)
}

// ValidateSkill checks a skill's text without writing anything.
func (s *Service) ValidateSkill(ctx context.Context, user, backendID string, req ValidateRequest) (Validation, error) {
	scope, err := req.check()
	if err != nil {
		return Validation{}, err
	}
	r, err := s.Requester(ctx, user, backendID)
	if err != nil {
		return Validation{}, err
	}
	req.Scope = scope
	v, err := decode[Validation](Call(ctx, r, false, http.MethodPost, "/api/skills/validate", req))
	if v.Checks == nil {
		v.Checks = []Check{}
	}
	return v, err
}

// CreateRequest is a skill to write.
type CreateRequest struct {
	Name     string `json:"name"`
	Content  string `json:"content"`
	Category string `json:"category,omitempty"`
	Scope    string `json:"scope,omitempty"`
	Project  string `json:"project,omitempty"`
}

// CreateSkill writes a new skill; it answers whether open chats get it on
// their next message.
func (s *Service) CreateSkill(ctx context.Context, user, backendID string, req CreateRequest) (bool, error) {
	scope, err := ValidateRequest{Name: req.Name, Content: req.Content, Scope: req.Scope, Project: req.Project}.check()
	if err != nil {
		return false, err
	}
	if req.Category != "" && !namePattern.MatchString(req.Category) {
		return false, bad("Pick a category of letters, digits and hyphens.")
	}
	if s.Locked("skills." + req.Name) {
		return false, lockedErr()
	}
	r, err := s.Requester(ctx, user, backendID)
	if err != nil {
		return false, err
	}
	req.Scope = scope
	ans, err := decode[liveAnswer](Call(ctx, r, false, http.MethodPost, "/api/skills", req))
	return ans.AppliedLive, err
}

// SaveSkillContent replaces a skill's SKILL.md.
func (s *Service) SaveSkillContent(ctx context.Context, user, backendID, name, content, project string) (bool, error) {
	if err := skillName(name); err != nil {
		return false, err
	}
	if err := projectSlug(project); err != nil {
		return false, err
	}
	if len(content) > maxSkillText {
		return false, bad("SKILL.md is too long.")
	}
	if s.Locked("skills." + name) {
		return false, lockedErr()
	}
	r, err := s.Requester(ctx, user, backendID)
	if err != nil {
		return false, err
	}
	body := map[string]string{fieldName: name, "content": content}
	if project != "" {
		body["project"] = project
	}
	ans, err := decode[liveAnswer](Call(ctx, r, false, http.MethodPut, "/api/skills/content", body))
	return ans.AppliedLive, err
}

// RemoveSkill deletes a skill the agent made or the person imported, or
// uninstalls one from the catalog. A skill that came with Talaria is only
// turned off.
func (s *Service) RemoveSkill(ctx context.Context, user, backendID, name string) (ActionResult, error) {
	if err := skillName(name); err != nil {
		return ActionResult{}, err
	}
	if s.Locked("skills." + name) {
		return ActionResult{}, lockedErr()
	}
	r, err := s.Requester(ctx, user, backendID)
	if err != nil {
		return ActionResult{}, err
	}
	ans, err := decode[struct {
		OK   bool `json:"ok"`
		Live bool `json:"applied_live"`
	}](Call(ctx, r, true, http.MethodPost, "/api/skills/delete", map[string]string{fieldName: name}))
	if err != nil {
		return ActionResult{}, err
	}
	return ActionResult{OK: ans.OK, Lines: []string{}, Live: ans.Live}, nil
}

// Export is a skill as a file.
type Export struct {
	Filename string
	Format   string
	Mime     string
	Data     []byte
	Files    int
	Scripts  int
}

// Export formats.
const (
	FormatZip     = "zip"
	FormatSkillMD = "skill.md"
)

// ExportSkill packs a skill as a .zip or a .skill.md with its files in it.
func (s *Service) ExportSkill(ctx context.Context, user, backendID, name, format, project string) (Export, error) {
	if err := skillName(name); err != nil {
		return Export{}, err
	}
	if err := projectSlug(project); err != nil {
		return Export{}, err
	}
	if format != FormatZip && format != FormatSkillMD {
		return Export{}, bad("Choose zip or skill.md.")
	}
	r, err := s.Requester(ctx, user, backendID)
	if err != nil {
		return Export{}, err
	}
	ans, err := decode[struct {
		Format  string `json:"format"`
		Mime    string `json:"mime"`
		Data    string `json:"data"`
		Files   int    `json:"files"`
		Scripts int    `json:"scripts"`
	}](Call(ctx, r, true, http.MethodGet, "/api/skills/export?"+scoped(url.Values{fieldName: {name}, "format": {format}}, project), nil))
	if err != nil {
		return Export{}, err
	}
	data, err := base64.StdEncoding.DecodeString(ans.Data)
	if err != nil {
		return Export{}, &Error{Status: http.StatusBadGateway, Message: notUnderstood}
	}
	ext := ".zip"
	if format == FormatSkillMD {
		ext = ".skill.md"
	}
	return Export{Filename: name + ext, Format: format, Mime: ans.Mime, Data: data, Files: ans.Files, Scripts: ans.Scripts}, nil
}

// Finding is one thing the scan of an import found.
type Finding struct {
	Severity    string `json:"severity"`
	Category    string `json:"category"`
	File        string `json:"file"`
	Line        int    `json:"line"`
	Description string `json:"description"`
}

// Scan is the safety check of an import.
type Scan struct {
	Verdict        string         `json:"verdict"`
	Summary        string         `json:"summary"`
	Policy         string         `json:"policy"` // allow, ask or block
	PolicyReason   string         `json:"policy_reason"`
	Findings       []Finding      `json:"findings"`
	SeverityCounts map[string]int `json:"severity_counts"`
}

// ImportPreview is an upload the agent unpacked and scanned, kept under
// Token until it is installed or discarded.
type ImportPreview struct {
	Token       string       `json:"token"`
	Filename    string       `json:"filename"`
	Name        string       `json:"name"`
	Description string       `json:"description"`
	SkillMD     string       `json:"skill_md"`
	Exists      bool         `json:"exists"`
	Files       []FileInfo   `json:"files"`
	Scripts     []ScriptInfo `json:"scripts"`
	Scan        Scan         `json:"scan"`
}

// PolicyBlock is the scan policy that forbids an install.
const PolicyBlock = "block"

// uploads remembers the file name of each preview, for the install's source.
type uploads struct {
	mu    sync.Mutex
	names map[string]upload
}

type upload struct {
	name string
	at   time.Time
}

func (u *uploads) remember(token, name string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.names == nil {
		u.names = map[string]upload{}
	}
	now := time.Now()
	for k, v := range u.names {
		if now.Sub(v.at) > uploadNameMemory {
			delete(u.names, k)
		}
	}
	if len(u.names) >= uploadNameCap {
		return
	}
	u.names[token] = upload{name, now}
}

func (u *uploads) take(token string) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	v := u.names[token]
	delete(u.names, token)
	return v.name
}

// PreviewImport hands a skill file to the agent, which unpacks it in
// quarantine and scans it. Nothing is installed or run.
func (s *Service) PreviewImport(ctx context.Context, user, backendID, filename string, data []byte) (ImportPreview, error) {
	if !ValidFilename(filename) {
		return ImportPreview{}, bad("That file name is not allowed.")
	}
	if len(data) == 0 {
		return ImportPreview{}, bad("The file is empty.")
	}
	if len(data) > MaxSkillUpload {
		return ImportPreview{}, &Error{Status: http.StatusRequestEntityTooLarge, Message: "The file is larger than 10 MB."}
	}
	r, err := s.Requester(ctx, user, backendID)
	if err != nil {
		return ImportPreview{}, err
	}
	p, err := decode[ImportPreview](Call(ctx, r, true, http.MethodPost, "/api/skills/import/preview",
		map[string]string{"filename": filename, "data": base64.StdEncoding.EncodeToString(data)}))
	if err != nil {
		return p, err
	}
	if p.Files == nil {
		p.Files = []FileInfo{}
	}
	if p.Scripts == nil {
		p.Scripts = []ScriptInfo{}
	}
	if p.Scan.Findings == nil {
		p.Scan.Findings = []Finding{}
	}
	s.uploads.remember(p.Token, filename)
	return p, nil
}

// InstallRequest installs a previewed upload. An empty Source is the file
// name the preview was made of.
type InstallRequest struct {
	Token      string `json:"token"`
	Scope      string `json:"scope,omitempty"`
	Project    string `json:"project,omitempty"`
	Source     string `json:"source"`
	SourceKind string `json:"source_kind"`
	Enabled    bool   `json:"enabled"`
}

// Installed is the answer to InstallImport.
type Installed struct {
	OK      bool   `json:"ok"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	Live    bool   `json:"applied_live"`
}

// InstallImport moves a previewed upload into the agent's skills. The agent
// refuses a scan that says block and a name that is already installed.
func (s *Service) InstallImport(ctx context.Context, user, backendID string, req InstallRequest) (Installed, error) {
	if !tokenPattern.MatchString(req.Token) {
		return Installed{}, bad("That upload expired. Choose the file again.")
	}
	if req.SourceKind != kindFile && req.SourceKind != kindUser {
		return Installed{}, bad("Unknown source.")
	}
	scope, err := scopeOf(req.Scope, req.Project)
	if err != nil {
		return Installed{}, err
	}
	req.Scope = scope
	if req.Source == "" {
		// A preview another replica made has no name here.
		if req.Source = s.uploads.take(req.Token); req.Source == "" {
			req.Source = "an uploaded file"
		}
	}
	if len(req.Source) > maxSourceLen || !utf8.ValidString(req.Source) {
		return Installed{}, bad("Say where the skill came from.")
	}
	r, err := s.Requester(ctx, user, backendID)
	if err != nil {
		return Installed{}, err
	}
	return decode[Installed](Call(ctx, r, true, http.MethodPost, "/api/skills/import/install", req))
}

// DiscardImport drops a previewed upload.
func (s *Service) DiscardImport(ctx context.Context, user, backendID, token string) error {
	if !tokenPattern.MatchString(token) {
		return bad("That upload expired. Choose the file again.")
	}
	r, err := s.Requester(ctx, user, backendID)
	if err != nil {
		return err
	}
	s.uploads.take(token)
	_, err = Call(ctx, r, false, http.MethodPost, "/api/skills/import/discard", map[string]string{"token": token})
	return err
}

// Draft is a SKILL.md the agent's model wrote from a request.
type Draft struct {
	Content     string `json:"content"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// DraftSkill asks the agent's model to write a SKILL.md. Nothing is saved.
func (s *Service) DraftSkill(ctx context.Context, user, backendID, request string) (Draft, error) {
	request = strings.TrimSpace(request)
	if request == "" || utf8.RuneCountInString(request) > maxDraftRequest {
		return Draft{}, bad("Describe the skill in 1 to 2000 characters.")
	}
	r, err := s.Requester(ctx, user, backendID)
	if err != nil {
		return Draft{}, err
	}
	return decode[Draft](Call(ctx, r, true, http.MethodPost, "/api/skills/draft", map[string]string{"request": request}))
}
