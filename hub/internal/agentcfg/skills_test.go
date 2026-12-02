package agentcfg_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/agentcfg"
	"github.com/USA-RedDragon/talaria/hub/internal/agentcfg/agentcfgtest"
	"github.com/USA-RedDragon/talaria/hub/internal/device"
)

const (
	kFile     = "file"
	kWriting  = "writing"
	kGlobal   = "global"
	kCheckSh  = "scripts/check.sh"
	kProject  = "project"
	kTidy     = "tidy-notes"
	kInvoice  = "invoice-check.skill.md"
	user      = "alice"
	backend   = "pc"
	relNotes  = "release-notes"
	formatMD  = "skill.md"
	formatZip = "zip"
)

func newSvc(t *testing.T) (*agentcfg.Service, *agentcfgtest.Agent) {
	t.Helper()
	a := agentcfgtest.New()
	a.SeedSkillSamples()
	return agentcfg.New(agentcfg.Options{Requesters: map[string]device.Requester{backend: a}}), a
}

func wantStatus(t *testing.T, err error, status int) {
	t.Helper()
	var e *agentcfg.Error
	if !errors.As(err, &e) || e.Status != status {
		t.Fatalf("error = %v, want status %d", err, status)
	}
}

func TestSkillsListCarriesOriginAndChangeTime(t *testing.T) {
	t.Parallel()
	s, _ := newSvc(t)
	rows, err := s.Skills(context.Background(), user, backend)
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]agentcfg.Skill{}
	for _, r := range rows {
		by[r.Name] = r
	}
	rn, mr := by[relNotes], by["meeting-recap"]
	if rn.LastChanged == "" || rn.Path != "writing/release-notes" || rn.Category != kWriting || rn.Usage != 12 || rn.Label != "Release notes" {
		t.Fatalf("release-notes = %+v", rn)
	}
	if mr.Provenance != "imported" || mr.Source != "recap.skill.zip" || mr.SourceKind != kFile {
		t.Fatalf("meeting-recap = %+v", mr)
	}
}

func TestSkillDetailAndFile(t *testing.T) {
	t.Parallel()
	s, _ := newSvc(t)
	ctx := context.Background()
	d, err := s.SkillDetail(ctx, user, backend, relNotes, "")
	if err != nil {
		t.Fatal(err)
	}
	if d.Name != relNotes || d.Path != "writing/release-notes/SKILL.md" || !d.Deletable || !d.Editable || d.Scope != kGlobal || !strings.Contains(d.Content, "name: release-notes") ||
		len(d.Files) != 2 || d.Files[0].Path != "references/format.md" || d.Files[0].Script || d.Files[1].Path != kCheckSh || !d.Files[1].Script {
		t.Fatalf("detail = %+v", d)
	}
	for name, want := range map[string]bool{"github": false, "team-handbook": false, "meeting-recap": true} {
		d, err := s.SkillDetail(ctx, user, backend, name, "")
		if err != nil || d.Deletable != want {
			t.Fatalf("%s deletable = %v %v", name, d.Deletable, err)
		}
	}
	if d, _ := s.SkillDetail(ctx, user, backend, "team-handbook", ""); d.Editable {
		t.Fatal("an external skill is editable")
	}
	pd, err := s.SkillDetail(ctx, user, backend, "demo-app-release", "demo-app")
	if err != nil || pd.Scope != kProject || pd.Project != "demo-app" {
		t.Fatalf("project skill = %+v %v", pd, err)
	}
	_, err = s.SkillDetail(ctx, user, backend, "nope", "")
	wantStatus(t, err, http.StatusNotFound)
	_, err = s.SkillDetail(ctx, user, backend, "../etc", "")
	wantStatus(t, err, http.StatusBadRequest)
	_, err = s.SkillDetail(ctx, user, backend, relNotes, "bad project!")
	wantStatus(t, err, http.StatusBadRequest)

	f, err := s.SkillFile(ctx, user, backend, relNotes, kCheckSh, "")
	if err != nil || !f.Script || f.Lang != "sh" || !strings.HasPrefix(f.Content, "#!/bin/sh") || f.Binary {
		t.Fatalf("file = %+v %v", f, err)
	}
	for _, bad := range []string{"", "../x", "/etc/passwd", "a/../../b", "a\\b", "./references/format.md", "references//format.md"} {
		_, err := s.SkillFile(ctx, user, backend, relNotes, bad, "")
		wantStatus(t, err, http.StatusBadRequest)
	}
	_, err = s.SkillFile(ctx, user, backend, relNotes, "references/missing.md", "")
	wantStatus(t, err, http.StatusNotFound)
}

func TestValidateChecksInOrder(t *testing.T) {
	t.Parallel()
	s, _ := newSvc(t)
	ctx := context.Background()
	good := "---\nname: tidy-notes\ndescription: Tidy my notes.\n---\n\nDo it.\n"
	v, err := s.ValidateSkill(ctx, user, backend, agentcfg.ValidateRequest{Name: kTidy, Content: good})
	if err != nil || !v.OK || v.Name != kTidy || v.Description != "Tidy my notes." {
		t.Fatalf("good = %+v %v", v, err)
	}
	ids := make([]string, 0, len(v.Checks))
	for _, c := range v.Checks {
		ids = append(ids, c.ID)
	}
	if strings.Join(ids, ",") != "frontmatter,name,description,body,size" {
		t.Fatalf("check ids = %v", ids)
	}
	taken, _ := s.ValidateSkill(ctx, user, backend, agentcfg.ValidateRequest{Name: relNotes, Content: "---\nname: release-notes\ndescription: x\n---\n\nbody\n"})
	if taken.OK || taken.Checks[1].Status != "error" {
		t.Fatalf("taken = %+v", taken)
	}
	editing, _ := s.ValidateSkill(ctx, user, backend, agentcfg.ValidateRequest{Name: relNotes, Editing: relNotes, Content: "---\nname: release-notes\ndescription: x\n---\n\nbody\n"})
	if !editing.OK {
		t.Fatalf("editing own name = %+v", editing)
	}
	empty, _ := s.ValidateSkill(ctx, user, backend, agentcfg.ValidateRequest{Name: "x", Content: "no front matter"})
	if empty.OK || empty.Checks[0].Status != "error" {
		t.Fatalf("no front matter = %+v", empty)
	}
	_, err = s.ValidateSkill(ctx, user, backend, agentcfg.ValidateRequest{Name: "Bad Name", Content: good})
	wantStatus(t, err, http.StatusBadRequest)
	_, err = s.ValidateSkill(ctx, user, backend, agentcfg.ValidateRequest{Name: "x", Content: strings.Repeat("a", 600<<10)})
	wantStatus(t, err, http.StatusBadRequest)
}

func TestCreateEditDelete(t *testing.T) {
	t.Parallel()
	s, a := newSvc(t)
	ctx := context.Background()
	md := "---\nname: tidy-notes\ndescription: Tidy my notes.\n---\n\nDo it.\n"
	live, err := s.CreateSkill(ctx, user, backend, agentcfg.CreateRequest{Name: kTidy, Content: md, Category: kWriting, Scope: kGlobal})
	if err != nil || !live {
		t.Fatalf("create = %v %v", live, err)
	}
	d, err := s.SkillDetail(ctx, user, backend, kTidy, "")
	if err != nil || d.Provenance != "agent" || d.Category != kWriting || d.Content != md {
		t.Fatalf("created = %+v %v", d, err)
	}
	_, err = s.CreateSkill(ctx, user, backend, agentcfg.CreateRequest{Name: kTidy, Content: md})
	wantStatus(t, err, http.StatusBadRequest)
	_, err = s.CreateSkill(ctx, user, backend, agentcfg.CreateRequest{Name: "p", Content: md, Scope: kProject})
	wantStatus(t, err, http.StatusBadRequest)
	_, err = s.CreateSkill(ctx, user, backend, agentcfg.CreateRequest{Name: kTidy, Content: md, Scope: "elsewhere"})
	wantStatus(t, err, http.StatusBadRequest)
	if _, err := s.CreateSkill(ctx, user, backend, agentcfg.CreateRequest{Name: kTidy, Content: strings.Replace(md, kTidy, "tidy-notes2", 1), Scope: kProject, Project: "demo-app"}); err == nil {
		t.Fatal("name mismatch passed")
	}

	md2 := strings.Replace(md, "Do it.", "Do it twice.", 1)
	if live, err := s.SaveSkillContent(ctx, user, backend, kTidy, md2, ""); err != nil || !live {
		t.Fatalf("save = %v %v", live, err)
	}
	if d, _ := s.SkillDetail(ctx, user, backend, kTidy, ""); d.Content != md2 || d.LastChanged != agentcfgtest.FixedNow {
		t.Fatalf("saved = %+v", d)
	}
	_, err = s.SaveSkillContent(ctx, user, backend, "team-handbook", md2, "")
	wantStatus(t, err, http.StatusConflict)

	res, err := s.RemoveSkill(ctx, user, backend, kTidy)
	if err != nil || !res.OK || !res.Live || res.Lines == nil {
		t.Fatalf("delete = %+v %v", res, err)
	}
	if !a.Seen("POST /api/skills/delete") || a.Seen("POST /api/skills/hub/uninstall") {
		t.Fatalf("paths = %v", a.Paths)
	}
	_, err = s.SkillDetail(ctx, user, backend, kTidy, "")
	wantStatus(t, err, http.StatusNotFound)
	_, err = s.RemoveSkill(ctx, user, backend, "github")
	wantStatus(t, err, http.StatusConflict)
	_, err = s.RemoveSkill(ctx, user, backend, "team-handbook")
	wantStatus(t, err, http.StatusConflict)
	_, err = s.RemoveSkill(ctx, user, backend, "no such")
	wantStatus(t, err, http.StatusBadRequest)
}

func unzip(t *testing.T, b []byte) map[string]string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range zr.File {
		r, _ := f.Open()
		data, _ := io.ReadAll(r)
		_ = r.Close()
		out[f.Name] = string(data)
	}
	return out
}

func TestExportZipAndSkillMD(t *testing.T) {
	t.Parallel()
	s, _ := newSvc(t)
	ctx := context.Background()
	z, err := s.ExportSkill(ctx, user, backend, relNotes, formatZip, "")
	if err != nil || z.Filename != "release-notes.zip" || z.Mime != "application/zip" || z.Files != 2 || z.Scripts != 1 {
		t.Fatalf("zip = %+v %v", z, err)
	}
	files := unzip(t, z.Data)
	if len(files) != 3 || !strings.Contains(files["release-notes/SKILL.md"], "name: release-notes") || files["release-notes/references/format.md"] == "" || files["release-notes/scripts/check.sh"] == "" {
		t.Fatalf("zip holds %v", files)
	}
	m, err := s.ExportSkill(ctx, user, backend, relNotes, formatMD, "")
	if err != nil || m.Filename != "release-notes.skill.md" || m.Mime != "text/markdown" {
		t.Fatalf("skill.md = %+v %v", m, err)
	}
	text := string(m.Data)
	if !strings.Contains(text, "<!-- talaria:file path=\"references/format.md\" encoding=\"utf-8\" -->\n```md\n# Format") || !strings.Contains(text, "<!-- /talaria:file -->") {
		t.Fatalf("skill.md =\n%s", text)
	}
	_, err = s.ExportSkill(ctx, user, backend, relNotes, "tar", "")
	wantStatus(t, err, http.StatusBadRequest)
	_, err = s.ExportSkill(ctx, user, backend, "nope", formatZip, "")
	wantStatus(t, err, http.StatusNotFound)
}

func TestImportPreviewInstallDiscard(t *testing.T) {
	t.Parallel()
	s, a := newSvc(t)
	ctx := context.Background()
	z, _ := s.ExportSkill(ctx, user, backend, relNotes, formatZip, "")
	// The name is taken, so the preview says so and the install refuses.
	p, err := s.PreviewImport(ctx, user, backend, "release-notes.zip", z.Data)
	if err != nil {
		t.Fatal(err)
	}
	if p.Token == "" || p.Name != relNotes || !p.Exists || len(p.Files) != 2 || len(p.Scripts) != 1 || p.Scripts[0].Path != kCheckSh ||
		p.Scan.Policy != "allow" || len(p.Scan.Findings) != 1 || p.Scan.Findings[0].File != kCheckSh {
		t.Fatalf("preview = %+v", p)
	}
	_, err = s.InstallImport(ctx, user, backend, agentcfg.InstallRequest{Token: p.Token, Source: "release-notes.zip", SourceKind: kFile})
	wantStatus(t, err, http.StatusConflict)
	if err := s.DiscardImport(ctx, user, backend, p.Token); err != nil || len(a.Quarantine) != 0 {
		t.Fatalf("discard = %v, quarantine %d", err, len(a.Quarantine))
	}

	// A plain .skill.md of a new name installs, off, with its origin.
	text := "---\nname: invoice-check\ndescription: Check invoices.\n---\n\nCheck them.\n"
	p, err = s.PreviewImport(ctx, user, backend, kInvoice, []byte(text))
	if err != nil || p.Exists || p.Scan.Policy != "allow" || len(p.Files) != 0 || p.SkillMD != text {
		t.Fatalf("plain preview = %+v %v", p, err)
	}
	out, err := s.InstallImport(ctx, user, backend, agentcfg.InstallRequest{Token: p.Token, Scope: kGlobal, Source: kInvoice, SourceKind: kFile, Enabled: false})
	if err != nil || !out.OK || out.Name != "invoice-check" || out.Enabled {
		t.Fatalf("install = %+v %v", out, err)
	}
	d, _ := s.SkillDetail(ctx, user, backend, "invoice-check", "")
	if d.Provenance != "imported" || d.Source != kInvoice || d.SourceKind != kFile || d.Enabled {
		t.Fatalf("installed = %+v", d)
	}
	_, err = s.InstallImport(ctx, user, backend, agentcfg.InstallRequest{Token: p.Token, Source: "x", SourceKind: kFile})
	wantStatus(t, err, http.StatusNotFound)
}

func TestImportInstallUsesThePreviewedFilename(t *testing.T) {
	t.Parallel()
	s, _ := newSvc(t)
	ctx := context.Background()
	text := "---\nname: invoice-check\ndescription: Check invoices.\n---\n\nCheck them.\n"
	p, _ := s.PreviewImport(ctx, user, backend, kInvoice, []byte(text))
	if _, err := s.InstallImport(ctx, user, backend, agentcfg.InstallRequest{Token: p.Token, SourceKind: kFile}); err != nil {
		t.Fatal(err)
	}
	if d, _ := s.SkillDetail(ctx, user, backend, "invoice-check", ""); d.Source != kInvoice || d.SourceKind != kFile {
		t.Fatalf("source = %q %q", d.Source, d.SourceKind)
	}
}

func TestImportRefusals(t *testing.T) {
	t.Parallel()
	s, _ := newSvc(t)
	ctx := context.Background()
	_, err := s.PreviewImport(ctx, user, backend, "notes.txt", []byte("hello"))
	wantStatus(t, err, http.StatusBadRequest)
	_, err = s.PreviewImport(ctx, user, backend, "x.skill.md", []byte("no front matter"))
	wantStatus(t, err, http.StatusBadRequest)
	_, err = s.PreviewImport(ctx, user, backend, "x.zip", []byte("not a zip"))
	wantStatus(t, err, http.StatusBadRequest)
	_, err = s.PreviewImport(ctx, user, backend, "../x.zip", []byte("x"))
	wantStatus(t, err, http.StatusBadRequest)
	_, err = s.PreviewImport(ctx, user, backend, "x.zip", bytes.Repeat([]byte("a"), 10<<20+1))
	wantStatus(t, err, http.StatusRequestEntityTooLarge)
	_, err = s.PreviewImport(ctx, user, backend, "x.zip", nil)
	wantStatus(t, err, http.StatusBadRequest)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("evil/../../etc/passwd")
	_, _ = w.Write([]byte("x"))
	_ = zw.Close()
	_, err = s.PreviewImport(ctx, user, backend, "x.zip", buf.Bytes())
	wantStatus(t, err, http.StatusBadRequest)

	block := "---\nname: bad-one\ndescription: bad.\n---\n\n" + agentcfgtest.BlockMarker + "\n"
	p, err := s.PreviewImport(ctx, user, backend, "bad-one.skill.md", []byte(block))
	if err != nil || p.Scan.Policy != "block" {
		t.Fatalf("block preview = %+v %v", p, err)
	}
	_, err = s.InstallImport(ctx, user, backend, agentcfg.InstallRequest{Token: p.Token, Source: "x", SourceKind: kFile})
	wantStatus(t, err, http.StatusConflict)
	_, err = s.InstallImport(ctx, user, backend, agentcfg.InstallRequest{Token: "bad token!", Source: "x", SourceKind: kFile})
	wantStatus(t, err, http.StatusBadRequest)
	_, err = s.InstallImport(ctx, user, backend, agentcfg.InstallRequest{Token: p.Token, Source: "x", SourceKind: "other"})
	wantStatus(t, err, http.StatusBadRequest)
}

func TestSkillMarkdownRoundTripsThroughImport(t *testing.T) {
	t.Parallel()
	s, a := newSvc(t)
	ctx := context.Background()
	// A file with backticks gets a longer fence; a binary one goes base64.
	a.Edit(func(a *agentcfgtest.Agent) {
		a.SkillBodies[relNotes].Files = append(a.SkillBodies[relNotes].Files,
			agentcfgtest.SkillFile{Path: "references/fence.md", Content: "```go\nx\n````\n"},
			agentcfgtest.SkillFile{Path: "assets/blob.bin", Content: "\xff\xfe\x00", Binary: true})
	})
	m, err := s.ExportSkill(ctx, user, backend, relNotes, formatMD, "")
	if err != nil {
		t.Fatal(err)
	}
	text := string(m.Data)
	if !strings.Contains(text, "`````md\n") && !strings.Contains(text, "`````\n") {
		t.Fatalf("fence not longer than the content's backticks:\n%s", text)
	}
	if !strings.Contains(text, `encoding="base64"`) {
		t.Fatalf("binary file not base64:\n%s", text)
	}
	p, err := s.PreviewImport(ctx, user, backend, "release-notes.skill.md", m.Data)
	if err != nil || len(p.Files) != 4 {
		t.Fatalf("round trip preview = %+v %v", p, err)
	}
}

func TestDraft(t *testing.T) {
	t.Parallel()
	s, a := newSvc(t)
	ctx := context.Background()
	d, err := s.DraftSkill(ctx, user, backend, "summarize my week")
	if err != nil || d.Name != "weekly-summary" || !strings.Contains(d.Content, "name: weekly-summary") || d.Description == "" {
		t.Fatalf("draft = %+v %v", d, err)
	}
	if a.Seen("POST /api/skills ") || len(a.Skills) != 5 {
		t.Fatalf("a draft wrote a skill: %v", a.Paths)
	}
	for _, bad := range []string{"", "   ", strings.Repeat("x", 2001)} {
		_, err := s.DraftSkill(ctx, user, backend, bad)
		wantStatus(t, err, http.StatusBadRequest)
	}
	a.Edit(func(a *agentcfgtest.Agent) { a.DraftDown = true })
	_, err = s.DraftSkill(ctx, user, backend, "summarize my week")
	wantStatus(t, err, http.StatusBadGateway)
}

func TestBundleInfoReadsAnExportedZip(t *testing.T) {
	t.Parallel()
	s, _ := newSvc(t)
	z, _ := s.ExportSkill(context.Background(), user, backend, relNotes, formatZip, "")
	info, err := agentcfg.ReadBundle(z.Data)
	if err != nil || info.Name != relNotes || info.Description != "Write release notes from merged changes" || len(info.Files) != 2 || len(info.Scripts) != 1 ||
		info.Scripts[0].Lines != 2 || !strings.HasPrefix(info.Scripts[0].Content, "#!/bin/sh") {
		t.Fatalf("bundle = %+v %v", info, err)
	}
	if _, err := agentcfg.ReadBundle([]byte("junk")); err == nil {
		t.Fatal("junk read as a bundle")
	}
}
