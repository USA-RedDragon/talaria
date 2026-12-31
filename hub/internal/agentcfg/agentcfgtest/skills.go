package agentcfgtest

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/goccy/go-yaml"
)

// What the fake agent's skill routes answer follows the contract in the
// Talaria skills feature (agent routes A1 to A12): the shapes, the order
// of the validation checks, the export formats and the refusals are the
// real agent's. Only the scan is a stand-in: it is deterministic.

// SkillFile is a linked file of a fake skill.
type SkillFile struct {
	Path    string
	Content string
	// Binary makes the file unreadable as text (file route: binary true).
	Binary bool
	// Exec is the executable bit.
	Exec bool
}

// SkillBody is a fake skill's SKILL.md text and its linked files.
type SkillBody struct {
	Content string
	Files   []SkillFile
}

// Quarantined is an upload the agent unpacked and scanned, waiting for
// install or discard.
type Quarantined struct {
	Filename string
	Name     string
	Body     SkillBody
	Block    bool
}

// FixedNow is what the fake's clock says: edits stamp last_changed with it.
const FixedNow = "2026-12-02T12:00:00Z"

// BlockMarker in an uploaded skill makes the fake scan answer policy block.
const BlockMarker = "TALARIA-FAKE-BLOCK"

// DraftSkillMD is the SKILL.md the fake's draft route writes.
const DraftSkillMD = "---\nname: weekly-summary\ndescription: Write a short summary of the week from my notes.\n---\n\n# Weekly summary\n\nRead the notes the user points to and write five bullet points.\n"

const (
	maxUpload      = 10 << 20
	maxPreviewText = 64 << 10
	maxFileText    = 512 << 10
	maxZipFiles    = 200
	maxUnpacked    = 50 << 20
	descBudget     = 240
	maxSkillChars  = 100_000
	detailKey      = "detail"
	scopeProject   = "project"
	scopeGlobal    = "global"
	kPath          = "path"
	kCategory      = "category"
	kLines         = "lines"
	kUsage         = "usage"
	kChanged       = "last_changed"
	kProvenance    = "provenance"
	kContent       = "content"
	kProject       = "project"
	kScript        = "script"
	kSource        = "source"
	kSourceKind    = "source_kind"
	kSize          = "size"
	kFiles         = "files"
	kToken         = "token"
	kOK            = "ok"
	provAgent      = "agent"
	provBundled    = "bundled"
	provExternal   = "external"
	provHub        = "hub"
	provImported   = "imported"
	skillEntry     = "SKILL.md"
	fmtZip         = "zip"
	fmtSkillMD     = "skill.md"
	unknownSkill   = "Skill not found."
)

type refusal string

func (r refusal) Error() string { return string(r) }

func refuse(format string, a ...any) error { return refusal(fmt.Sprintf(format, a...)) }

func seedSkills(a *Agent) {
	a.SkillBodies = map[string]*SkillBody{
		"github":        {Content: skillMD("github", "Work with GitHub", "Use the gh CLI.")},
		"weather-brief": {Content: skillMD("weather-brief", "Short forecasts", "Give a two sentence forecast.")},
		projectKey("demo-app", "demo-app-release"): {Content: skillMD("demo-app-release", "Release the demo app", "Run the release checklist.")},
	}
	a.Projects = map[string]bool{"demo-app": true}
	a.Quarantine = map[string]*Quarantined{}
	a.Draft = DraftSkillMD
	for _, r := range a.Skills {
		r[kPath], r[kCategory], r[kUsage] = r[kName], "", 0
		r[kChanged] = "2026-10-01T08:00:00Z"
	}
}

// SeedSkillSamples adds skills of every origin to the list, with linked files
// (call it with the agent's lock held, or before sharing the agent): an
// agent-made one in a category with a reference file and a script, an
// imported one, and a read-only one from a shared folder.
func (a *Agent) SeedSkillSamples() {
	a.Skills = append(a.Skills,
		map[string]any{kName: "release-notes", kDesc: "Write release notes from merged changes", kEnabled: true, kProvenance: provAgent, kPath: "writing/release-notes", kCategory: "writing", kUsage: 12, kChanged: "2026-11-28T09:30:00Z"},
		map[string]any{kName: "meeting-recap", kDesc: "Turn meeting notes into a recap", kEnabled: false, kProvenance: provImported, kPath: "meeting-recap", kCategory: "", kUsage: 2,
			kChanged: "2026-11-30T17:45:00Z", kSource: "recap.skill.zip", kSourceKind: "file"},
		map[string]any{kName: "team-handbook", kDesc: "The team's handbook", kEnabled: true, kProvenance: provExternal, kPath: "team-handbook", kCategory: "", kUsage: 5, kChanged: "2026-09-14T12:00:00Z"})
	a.SkillBodies["release-notes"] = &SkillBody{Content: skillMD("release-notes", "Write release notes from merged changes", "Group changes as in references/format.md."),
		Files: []SkillFile{
			{Path: "references/format.md", Content: "# Format\n\n- Added\n- Fixed\n"},
			{Path: "scripts/check.sh", Content: "#!/bin/sh\necho checking\n", Exec: true},
		}}
	a.SkillBodies["meeting-recap"] = &SkillBody{Content: skillMD("meeting-recap", "Turn meeting notes into a recap", "List decisions and owners.")}
	a.SkillBodies["team-handbook"] = &SkillBody{Content: skillMD("team-handbook", "The team's handbook", "Read the handbook first.")}
}

func skillMD(name, desc, body string) string {
	return "---\nname: " + name + "\ndescription: " + desc + "\n---\n\n" + body + "\n"
}

func projectKey(slug, name string) string { return "project:" + slug + "/" + name }

func detailErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	write(w, map[string]any{detailKey: msg})
}

func (a *Agent) row(name string) map[string]any {
	for _, r := range a.Skills {
		if r[kName] == name {
			return r
		}
	}
	return nil
}

// lookup finds a skill by name in the global scope or in a project's.
func (a *Agent) lookup(name, project string) (row map[string]any, body *SkillBody, ok bool) {
	if project != "" {
		if !a.Projects[project] {
			return nil, nil, false
		}
		b := a.SkillBodies[projectKey(project, name)]
		if b == nil {
			return nil, nil, false
		}
		return map[string]any{kName: name, kDesc: frontMatter(b.Content).desc, kEnabled: true, kProvenance: provAgent, kPath: name,
			kCategory: "", kUsage: 0, kChanged: FixedNow}, b, true
	}
	row = a.row(name)
	if row == nil {
		return nil, nil, false
	}
	body = a.SkillBodies[name]
	if body == nil {
		body = &SkillBody{Content: skillMD(name, str(row[kDesc]), "Body.")}
		a.SkillBodies[name] = body
	}
	return row, body, true
}

func str(v any) string { s, _ := v.(string); return s }

type fm struct {
	found      bool
	name, desc string
	body       string
}

func frontMatter(content string) fm {
	text := strings.ReplaceAll(strings.TrimPrefix(content, "\ufeff"), "\r\n", "\n")
	rest, ok := strings.CutPrefix(text, "---\n")
	if !ok {
		return fm{body: content}
	}
	head, body, ok := strings.Cut(rest, "\n---")
	var fields map[string]any
	if !ok || strings.ContainsRune(text, 0) || yaml.Unmarshal([]byte(head), &fields) != nil {
		return fm{body: content}
	}
	name, _ := fields[kName].(string)
	desc, _ := fields["description"].(string)
	return fm{found: true, body: strings.TrimLeft(body, "\n"), name: name, desc: desc}
}

var skillName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

type check struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Message string `json:"message"`
}

// validate runs the checks of POST /api/skills/validate.
func (a *Agent) validate(name, content, scope, project, editing string) (ok bool, f fm, checks []check) {
	f = frontMatter(content)
	add := func(id, status, msg string) { checks = append(checks, check{id, status, msg}) }
	if f.found && (f.name != "" || f.desc != "") {
		add("frontmatter", "ok", "Front matter found.")
	} else {
		add("frontmatter", "error", "SKILL.md needs front matter with a name and a description.")
	}
	switch {
	case !skillName.MatchString(f.name):
		add(kName, "error", "The name must be lowercase letters, digits and hyphens.")
	case f.name != name:
		add(kName, "error", "The name in the front matter must match the name field.")
	case a.taken(f.name, scope, project) && f.name != editing:
		add(kName, "error", "A skill named "+f.name+" already exists.")
	default:
		add(kName, "ok", f.name+" is a good name.")
	}
	switch n := utf8.RuneCountInString(f.desc); {
	case n == 0:
		add("description", "error", "Add a description.")
	case n > descBudget:
		add("description", "warn", fmt.Sprintf("%d characters. Keep it under %d so it fits the skill index.", n, descBudget))
	default:
		add("description", "ok", fmt.Sprintf("%d characters.", n))
	}
	if strings.TrimSpace(f.body) == "" {
		add("body", "error", "Write what the skill should do.")
	} else {
		add("body", "ok", "The skill has instructions.")
	}
	if utf8.RuneCountInString(content) > maxSkillChars {
		add("size", "error", "SKILL.md is too long.")
	} else {
		add("size", "ok", "The size is fine.")
	}
	ok = true
	for _, c := range checks {
		if c.Status == "error" {
			ok = false
		}
	}
	return ok, f, checks
}

func (a *Agent) taken(name, scope, project string) bool {
	if scope == scopeProject {
		return a.SkillBodies[projectKey(project, name)] != nil
	}
	return a.row(name) != nil
}

func isScript(f SkillFile) bool {
	return strings.HasPrefix(f.Path, "scripts/") || f.Exec || strings.HasPrefix(f.Content, "#!")
}

func lang(p string) string {
	switch strings.TrimPrefix(path.Ext(p), ".") {
	case "md":
		return "md"
	case "sh":
		return "sh"
	case "bash":
		return "bash"
	case "py":
		return "py"
	case "js":
		return "js"
	case "ts":
		return "ts"
	case "json":
		return "json"
	case "yaml", "yml":
		return "yaml"
	case "toml":
		return "toml"
	case "txt":
		return "txt"
	}
	return ""
}

type fileInfo struct {
	Path   string `json:"path"`
	Size   int    `json:"size"`
	Script bool   `json:"script"`
}

func fileInfos(files []SkillFile) []fileInfo {
	out := make([]fileInfo, 0, len(files))
	for _, f := range files {
		out = append(out, fileInfo{f.Path, len(f.Content), isScript(f)})
	}
	slices.SortFunc(out, func(x, y fileInfo) int { return strings.Compare(x.Path, y.Path) })
	return out
}

func (a *Agent) skillRoutes() {
	m := a.mux
	lock := func(h func(w http.ResponseWriter, r *http.Request)) func(http.ResponseWriter, *http.Request) {
		return func(w http.ResponseWriter, r *http.Request) {
			a.mu.Lock()
			defer a.mu.Unlock()
			h(w, r)
		}
	}
	m.HandleFunc("GET /api/skills/detail", lock(a.skillDetail))
	m.HandleFunc("GET /api/skills/file", lock(a.skillFile))
	m.HandleFunc("POST /api/skills/validate", lock(a.skillValidate))
	m.HandleFunc("POST /api/skills", lock(a.skillCreate))
	m.HandleFunc("PUT /api/skills/content", lock(a.skillSave))
	m.HandleFunc("POST /api/skills/delete", lock(a.skillDelete))
	m.HandleFunc("GET /api/skills/export", lock(a.skillExport))
	m.HandleFunc("POST /api/skills/import/preview", lock(a.importPreview))
	m.HandleFunc("POST /api/skills/import/install", lock(a.importInstall))
	m.HandleFunc("POST /api/skills/import/discard", lock(a.importDiscard))
	m.HandleFunc("POST /api/skills/draft", lock(a.skillDraft))
}

func (a *Agent) skillDetail(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	row, body, ok := a.lookup(q.Get(kName), q.Get(kProject))
	if !ok {
		detailErr(w, http.StatusNotFound, unknownSkill)
		return
	}
	prov := str(row[kProvenance])
	scope, project := scopeGlobal, ""
	if q.Get(kProject) != "" {
		scope, project = scopeProject, q.Get(kProject)
	}
	p := str(row[kPath]) + "/SKILL.md"
	out := map[string]any{kName: row[kName], kDesc: row[kDesc], kCategory: row[kCategory], kPath: p, kProvenance: prov,
		kSource: row[kSource], kSourceKind: row[kSourceKind], kEnabled: row[kEnabled], kUsage: row[kUsage], kChanged: row[kChanged],
		"scope": scope, kProject: project, "deletable": prov == provAgent || prov == provImported || prov == provHub,
		"editable": prov != provExternal, kContent: body.Content, kFiles: fileInfos(body.Files)}
	for _, k := range []string{kSource, kSourceKind} {
		if out[k] == nil {
			out[k] = ""
		}
	}
	write(w, out)
}

func (a *Agent) skillFile(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	_, body, ok := a.lookup(q.Get(kName), q.Get(kProject))
	if !ok {
		detailErr(w, http.StatusNotFound, unknownSkill)
		return
	}
	for _, f := range body.Files {
		if f.Path != q.Get(kPath) {
			continue
		}
		content, binary := f.Content, f.Binary
		if binary || len(content) > maxFileText || !utf8.ValidString(content) {
			content, binary = "", true
		}
		write(w, map[string]any{kPath: f.Path, kContent: content, kSize: len(f.Content), "binary": binary, kScript: isScript(f), "lang": lang(f.Path)})
		return
	}
	detailErr(w, http.StatusNotFound, "That file is not part of this skill.")
}

type validateBody struct {
	Name    string `json:"name"`
	Content string `json:"content"`
	Scope   string `json:"scope"`
	Project string `json:"project"`
	Editing string `json:"editing"`
}

func (a *Agent) skillValidate(w http.ResponseWriter, r *http.Request) {
	var b validateBody
	if json.NewDecoder(r.Body).Decode(&b) != nil {
		detailErr(w, http.StatusUnprocessableEntity, "Bad request.")
		return
	}
	if b.Scope == scopeProject && !a.Projects[b.Project] {
		detailErr(w, http.StatusNotFound, "Unknown project.")
		return
	}
	ok, f, checks := a.validate(b.Name, b.Content, b.Scope, b.Project, b.Editing)
	write(w, map[string]any{kOK: ok, kName: f.name, kDesc: f.desc, "checks": checks})
}

func firstError(checks []check) string {
	for _, c := range checks {
		if c.Status == "error" {
			return c.Message
		}
	}
	return ""
}

func (a *Agent) skillCreate(w http.ResponseWriter, r *http.Request) {
	var b struct {
		validateBody
		Category string `json:"category"`
	}
	if json.NewDecoder(r.Body).Decode(&b) != nil {
		detailErr(w, http.StatusUnprocessableEntity, "Bad request.")
		return
	}
	if b.Scope == scopeProject && !a.Projects[b.Project] {
		detailErr(w, http.StatusNotFound, "Unknown project.")
		return
	}
	ok, _, checks := a.validate(b.Name, b.Content, b.Scope, b.Project, "")
	if !ok {
		detailErr(w, http.StatusBadRequest, firstError(checks))
		return
	}
	if b.Scope == scopeProject {
		a.SkillBodies[projectKey(b.Project, b.Name)] = &SkillBody{Content: b.Content}
	} else {
		p := b.Name
		if b.Category != "" {
			p = b.Category + "/" + b.Name
		}
		a.Skills = append(a.Skills, map[string]any{kName: b.Name, kDesc: frontMatter(b.Content).desc, kEnabled: true, kProvenance: provAgent, kPath: p,
			kCategory: b.Category, kUsage: 0, kChanged: FixedNow})
		a.SkillBodies[b.Name] = &SkillBody{Content: b.Content}
	}
	write(w, a.live(map[string]any{"success": true, kName: b.Name, "message": "Skill '" + b.Name + "' created."}))
}

func (a *Agent) skillSave(w http.ResponseWriter, r *http.Request) {
	var b validateBody
	if json.NewDecoder(r.Body).Decode(&b) != nil {
		detailErr(w, http.StatusUnprocessableEntity, "Bad request.")
		return
	}
	row, body, ok := a.lookup(b.Name, b.Project)
	if !ok {
		detailErr(w, http.StatusNotFound, "Skill '"+b.Name+"' not found.")
		return
	}
	if str(row[kProvenance]) == provExternal {
		detailErr(w, http.StatusConflict, "This skill lives in a shared folder and is read-only here.")
		return
	}
	scope := scopeGlobal
	if b.Project != "" {
		scope = scopeProject
	}
	if ok, _, checks := a.validate(b.Name, b.Content, scope, b.Project, b.Name); !ok {
		detailErr(w, http.StatusBadRequest, firstError(checks))
		return
	}
	body.Content = b.Content
	if b.Project == "" {
		row[kChanged] = FixedNow
		row[kDesc] = frontMatter(b.Content).desc
	}
	write(w, a.live(map[string]any{"success": true, kName: b.Name}))
}

func (a *Agent) skillDelete(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Name string `json:"name"`
	}
	if json.NewDecoder(r.Body).Decode(&b) != nil {
		detailErr(w, http.StatusUnprocessableEntity, "Bad request.")
		return
	}
	row := a.row(b.Name)
	if row == nil {
		detailErr(w, http.StatusNotFound, unknownSkill)
		return
	}
	switch str(row[kProvenance]) {
	case provBundled:
		detailErr(w, http.StatusConflict, "This skill came with Talaria. Turn it off instead.")
		return
	case provExternal:
		detailErr(w, http.StatusConflict, "This skill lives in a shared folder. Remove it there.")
		return
	}
	a.Skills = slices.DeleteFunc(a.Skills, func(r map[string]any) bool { return r[kName] == b.Name })
	delete(a.SkillBodies, b.Name)
	write(w, a.live(map[string]any{kOK: true, kName: b.Name}))
}

// ---- export ----

// ExportedSkill is the file produced by Export.
type ExportedSkill struct {
	Filename string `json:"filename"`
	Format   string `json:"format"`
	Mime     string `json:"mime"`
	Size     int    `json:"size"`
	Data     string `json:"data"`
	Files    int    `json:"files"`
	Scripts  int    `json:"scripts"`
}

// Export builds the file of an export in the form of A8.
func Export(name string, body SkillBody, format string) (ExportedSkill, error) {
	scripts := 0
	for _, f := range body.Files {
		if isScript(f) {
			scripts++
		}
	}
	var data []byte
	e := ExportedSkill{Format: format, Files: len(body.Files), Scripts: scripts}
	switch format {
	case fmtZip:
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		put := func(p, content string) error {
			w, err := zw.CreateHeader(&zip.FileHeader{Name: name + "/" + p, Method: zip.Deflate})
			if err != nil {
				return err
			}
			_, err = io.WriteString(w, content)
			return err
		}
		if err := put(skillEntry, body.Content); err != nil {
			return e, err
		}
		for _, f := range body.Files {
			if err := put(f.Path, f.Content); err != nil {
				return e, err
			}
		}
		if err := zw.Close(); err != nil {
			return e, err
		}
		data, e.Filename, e.Mime = buf.Bytes(), name+".zip", "application/zip"
	case fmtSkillMD:
		data, e.Filename, e.Mime = []byte(SkillMarkdown(body)), name+".skill.md", "text/markdown"
	default:
		return e, refuse("unknown format %q", format)
	}
	e.Size, e.Data = len(data), base64.StdEncoding.EncodeToString(data)
	return e, nil
}

// SkillMarkdown is the .skill.md text of a skill: SKILL.md, then a block per
// linked file whose fence is one backtick longer than the longest run of
// backticks in the content (at least three).
func SkillMarkdown(body SkillBody) string {
	var b strings.Builder
	b.WriteString(body.Content)
	if !strings.HasSuffix(body.Content, "\n") {
		b.WriteString("\n")
	}
	for _, f := range body.Files {
		enc, content, l := "utf-8", f.Content, lang(f.Path)
		if f.Binary || !utf8.ValidString(f.Content) {
			enc, content, l = "base64", base64.StdEncoding.EncodeToString([]byte(f.Content)), "text"
		}
		fence := strings.Repeat("`", max(3, longestRun(content, '`')+1))
		fmt.Fprintf(&b, "\n<!-- talaria:file path=%q encoding=%q -->\n%s%s\n%s\n%s\n<!-- /talaria:file -->\n", f.Path, enc, fence, l, content, fence)
	}
	return b.String()
}

func longestRun(s string, c byte) int {
	best, cur := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == c {
			cur++
			best = max(best, cur)
			continue
		}
		cur = 0
	}
	return best
}

func (a *Agent) skillExport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	_, body, ok := a.lookup(q.Get(kName), q.Get(kProject))
	if !ok {
		detailErr(w, http.StatusNotFound, unknownSkill)
		return
	}
	e, err := Export(q.Get(kName), *body, q.Get("format"))
	if err != nil {
		detailErr(w, http.StatusBadRequest, "Choose zip or skill.md.")
		return
	}
	write(w, e)
}

// ---- import ----

var blockStart = regexp.MustCompile(`^<!-- talaria:file path="((?:[^"\\]|\\.)*)" encoding="([a-z0-9-]+)" -->$`)

// ParseSkillMarkdown reads a .skill.md or plain SKILL.md: the text before
// the first file block is SKILL.md, each block is a linked file.
func ParseSkillMarkdown(text string) (SkillBody, error) {
	lines := strings.Split(text, "\n")
	var skill []string
	var body SkillBody
	i := 0
	for ; i < len(lines) && !blockStart.MatchString(lines[i]); i++ {
		skill = append(skill, lines[i])
	}
	body.Content = strings.Join(skill, "\n")
	for i < len(lines) {
		m := blockStart.FindStringSubmatch(lines[i])
		if m == nil {
			return body, refuse("unexpected text between file blocks")
		}
		p, err := strconv.Unquote(`"` + m[1] + `"`)
		if err != nil {
			return body, err
		}
		i++
		if i >= len(lines) || !strings.HasPrefix(lines[i], "```") {
			return body, refuse("file block without a fence")
		}
		fence := lines[i][:len(lines[i])-len(strings.TrimLeft(lines[i], "`"))]
		i++
		var content []string
		for ; i < len(lines) && lines[i] != fence; i++ {
			content = append(content, lines[i])
		}
		if i >= len(lines) {
			return body, refuse("file block without a closing fence")
		}
		i++
		if i >= len(lines) || lines[i] != "<!-- /talaria:file -->" {
			return body, refuse("file block without a closing marker")
		}
		i++
		for i < len(lines) && lines[i] == "" {
			i++
		}
		text := strings.Join(content, "\n")
		f := SkillFile{Path: p, Content: text}
		if m[2] == "base64" {
			raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(text))
			if err != nil {
				return body, err
			}
			f.Content, f.Binary = string(raw), true
		}
		body.Files = append(body.Files, f)
	}
	return body, nil
}

func safeMember(p string) bool {
	return fs.ValidPath(p) && p != "." && !strings.ContainsAny(p, "\\:\x00")
}

func metadata(p string) bool {
	for part := range strings.SplitSeq(p, "/") {
		switch part {
		case ".git", ".svn", ".hg", ".DS_Store", "__MACOSX", "__pycache__":
			return true
		}
	}
	return strings.HasSuffix(p, ".pyc")
}

func (a *Agent) unpack(filename string, raw []byte) (SkillBody, error) {
	lower := strings.ToLower(filename)
	if strings.HasSuffix(lower, ".zip") {
		return unzipSkill(raw)
	}
	if !strings.HasSuffix(lower, ".md") {
		return SkillBody{}, refuse("Choose a .zip or .skill.md file.")
	}
	if !utf8.Valid(raw) {
		return SkillBody{}, refuse("That file is not a skill.")
	}
	body, err := ParseSkillMarkdown(string(raw))
	if err != nil {
		return SkillBody{}, refuse("That file is not a skill: %v.", err)
	}
	if len(body.Files) >= maxZipFiles {
		return SkillBody{}, refuse("The skill has more than %d files.", maxZipFiles)
	}
	seen := map[string]bool{skillEntry: true}
	for _, file := range body.Files {
		if !safeMember(file.Path) || seen[file.Path] {
			return SkillBody{}, refuse("The skill holds an unsafe or repeated path.")
		}
		seen[file.Path] = true
	}
	body.Files = slices.DeleteFunc(body.Files, func(file SkillFile) bool { return metadata(file.Path) })
	return body, nil
}

func unzipSkill(raw []byte) (SkillBody, error) {
	zr, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return SkillBody{}, refuse("That file is not a zip archive.")
	}
	var total uint64
	members := make(map[string]*zip.File)
	for _, f := range zr.File {
		if !safeMember(strings.TrimSuffix(f.Name, "/")) {
			return SkillBody{}, refuse("The archive holds an unsafe path.")
		}
		if f.FileInfo().IsDir() || metadata(f.Name) {
			continue
		}
		if len(members) >= maxZipFiles {
			return SkillBody{}, refuse("The archive has more than %d files.", maxZipFiles)
		}
		if f.UncompressedSize64 > maxUnpacked-total {
			return SkillBody{}, refuse("The archive is larger than 50 MB unpacked.")
		}
		total += f.UncompressedSize64
		if members[f.Name] != nil {
			return SkillBody{}, refuse("The archive holds a duplicate file.")
		}
		members[f.Name] = f
	}
	prefix := ""
	if members[skillEntry] == nil {
		for name := range members {
			if strings.Count(name, "/") == 1 && path.Base(name) == skillEntry {
				prefix = path.Dir(name) + "/"
				break
			}
		}
	}
	files := make(map[string]SkillFile)
	links := make(map[string]string)
	for name, f := range members {
		rel, ok := strings.CutPrefix(name, prefix)
		if !ok {
			return SkillBody{}, refuse("The archive holds a file outside the skill.")
		}
		rc, err := f.Open()
		if err != nil {
			return SkillBody{}, err
		}
		data, err := io.ReadAll(io.LimitReader(rc, maxUnpacked+1))
		_ = rc.Close()
		if err != nil {
			return SkillBody{}, err
		}
		if f.Mode()&fs.ModeSymlink != 0 {
			target := string(data)
			if target == "" || path.IsAbs(target) || strings.ContainsAny(target, "\\:\x00") {
				return SkillBody{}, refuse("The archive holds an unsafe link.")
			}
			links[rel] = path.Join(path.Dir(rel), target)
		}
		files[rel] = SkillFile{Path: rel, Content: string(data), Binary: !utf8.Valid(data), Exec: f.Mode()&0o111 != 0}
	}
	return flattenSkill(files, links)
}

func flattenSkill(files map[string]SkillFile, links map[string]string) (SkillBody, error) {
	var body SkillBody
	if _, ok := files[skillEntry]; !ok {
		return body, refuse("There is no SKILL.md in this file.")
	}
	remaining := maxUnpacked
	for name := range files {
		for i := range name {
			if name[i] == '/' {
				if _, exists := files[name[:i]]; exists {
					return body, refuse("A file is also a directory.")
				}
			}
		}
		target := name
		for i := 0; links[target] != ""; i++ {
			if i >= len(links) {
				return body, refuse("The archive holds a circular link.")
			}
			target = links[target]
		}
		file, ok := files[target]
		if !ok {
			return body, refuse("The archive holds a link outside the skill or to a missing file.")
		}
		remaining -= len(file.Content)
		if remaining < 0 {
			return body, refuse("The archive is larger than 50 MB unpacked.")
		}
		if name == skillEntry {
			body.Content = file.Content
		} else {
			file.Path = name
			body.Files = append(body.Files, file)
		}
	}
	slices.SortFunc(body.Files, func(a, b SkillFile) int { return strings.Compare(a.Path, b.Path) })
	return body, nil
}

type scanFinding struct {
	Severity    string `json:"severity"`
	Category    string `json:"category"`
	File        string `json:"file"`
	Line        int    `json:"line"`
	Description string `json:"description"`
}

func scan(body SkillBody) (map[string]any, bool) {
	findings := []scanFinding{}
	counts := map[string]int{"critical": 0, "high": 0, "medium": 0, "low": 0}
	block := strings.Contains(body.Content, BlockMarker)
	for _, f := range body.Files {
		if strings.Contains(f.Content, BlockMarker) {
			block = true
		}
		if isScript(f) {
			findings = append(findings, scanFinding{"medium", "scripts", f.Path, 1, "This skill includes a script that the agent may run."})
			counts["medium"]++
		}
	}
	verdict, policy, reason, summary := "safe", "allow", "No problems found.", "No problems found."
	switch {
	case block:
		findings = append(findings, scanFinding{"critical", "malicious", skillEntry, 1, "The skill asks the agent to run a destructive command."})
		counts["critical"]++
		verdict, policy, reason, summary = "dangerous", "block", "The scan found a critical problem.", "One critical finding."
	case len(findings) > 0:
		verdict, reason, summary = "caution", "Community skills without critical findings are allowed.", readSummary(len(findings))
	}
	return map[string]any{"verdict": verdict, "summary": summary, "policy": policy, "policy_reason": reason, "findings": findings, "severity_counts": counts}, block
}

func (a *Agent) importPreview(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Filename string `json:"filename"`
		Data     string `json:"data"`
	}
	if json.NewDecoder(r.Body).Decode(&b) != nil {
		detailErr(w, http.StatusUnprocessableEntity, "Bad request.")
		return
	}
	raw, err := base64.StdEncoding.DecodeString(b.Data)
	if err != nil {
		detailErr(w, http.StatusBadRequest, "That file is not a skill.")
		return
	}
	if len(raw) > maxUpload {
		detailErr(w, http.StatusRequestEntityTooLarge, "The file is larger than 10 MB.")
		return
	}
	body, err := a.unpack(b.Filename, raw)
	if err != nil {
		detailErr(w, http.StatusBadRequest, err.Error())
		return
	}
	f := frontMatter(body.Content)
	if !f.found || !skillName.MatchString(f.name) || strings.TrimSpace(f.desc) == "" || !utf8.ValidString(body.Content) {
		detailErr(w, http.StatusBadRequest, "SKILL.md needs front matter with a valid name and a description.")
		return
	}
	report, block := scan(body)
	a.nextToken++
	token := fmt.Sprintf("imp-%012x", a.nextToken)
	a.Quarantine[token] = &Quarantined{Filename: b.Filename, Name: f.name, Body: body, Block: block}
	scripts := []map[string]any{}
	for _, file := range body.Files {
		if !isScript(file) {
			continue
		}
		content := file.Content
		if len(content) > maxPreviewText {
			content = content[:maxPreviewText]
		}
		scripts = append(scripts, map[string]any{kPath: file.Path, kLines: countLines(file.Content), kContent: content})
	}
	write(w, map[string]any{kToken: token, "filename": b.Filename, kName: f.name, kDesc: f.desc, "skill_md": body.Content, "exists": a.row(f.name) != nil,
		kFiles: fileInfos(body.Files), "scripts": scripts, "scan": report})
}

func (a *Agent) importInstall(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Token      string `json:"token"`
		Scope      string `json:"scope"`
		Project    string `json:"project"`
		Source     string `json:"source"`
		SourceKind string `json:"source_kind"`
		Enabled    bool   `json:"enabled"`
	}
	if json.NewDecoder(r.Body).Decode(&b) != nil {
		detailErr(w, http.StatusUnprocessableEntity, "Bad request.")
		return
	}
	q := a.Quarantine[b.Token]
	if q == nil {
		detailErr(w, http.StatusNotFound, "That upload expired. Choose the file again.")
		return
	}
	if q.Block {
		detailErr(w, http.StatusConflict, "The scan found a critical problem.")
		return
	}
	if b.Scope == scopeProject && !a.Projects[b.Project] {
		detailErr(w, http.StatusNotFound, "Unknown project.")
		return
	}
	if a.taken(q.Name, b.Scope, b.Project) {
		detailErr(w, http.StatusConflict, "A skill named "+q.Name+" is already installed.")
		return
	}
	body := q.Body
	if b.Scope == scopeProject {
		a.SkillBodies[projectKey(b.Project, q.Name)] = &body
	} else {
		a.Skills = append(a.Skills, map[string]any{kName: q.Name, kDesc: frontMatter(body.Content).desc, kEnabled: b.Enabled, kProvenance: provImported, kPath: q.Name,
			kCategory: "", kUsage: 0, kChanged: FixedNow, kSource: b.Source, kSourceKind: b.SourceKind})
		a.SkillBodies[q.Name] = &body
	}
	delete(a.Quarantine, b.Token)
	write(w, a.live(map[string]any{kOK: true, kName: q.Name, kEnabled: b.Enabled}))
}

func (a *Agent) importDiscard(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	delete(a.Quarantine, b.Token)
	write(w, map[string]any{kOK: true})
}

func (a *Agent) skillDraft(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Request string `json:"request"`
	}
	if json.NewDecoder(r.Body).Decode(&b) != nil {
		detailErr(w, http.StatusUnprocessableEntity, "Bad request.")
		return
	}
	if n := utf8.RuneCountInString(b.Request); n < 1 || n > 2000 {
		detailErr(w, http.StatusUnprocessableEntity, "Describe the skill in 1 to 2000 characters.")
		return
	}
	if a.DraftDown {
		detailErr(w, http.StatusBadGateway, "No model answered. Try again in a moment.")
		return
	}
	f := frontMatter(a.Draft)
	write(w, map[string]any{kContent: a.Draft, kName: f.name, kDesc: f.desc})
}

func countLines(s string) int {
	n := strings.Count(s, "\n")
	if s != "" && !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

// readSummary is the scan's words for the scripts to read; the real scan
// says "1 script" for one.
func readSummary(n int) string {
	if n == 1 {
		return "1 script to read before you install."
	}
	return fmt.Sprintf("%d scripts to read before you install.", n)
}
