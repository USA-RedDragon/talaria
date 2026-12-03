package web_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/agentcfg/agentcfgtest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/notify"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
)

const (
	scopeGlobal = "global"
	keyProject  = "project"
	demoApp     = "demo-app"
	keyScope    = "scope"
	pInstall    = "install"
	nowhere     = "nowhere"
	keyRequest  = "request"
	sk          = "/skills"
	relNotes    = "release-notes"
	invoiceMD   = "---\nname: invoice-check\ndescription: Check invoices.\n---\n\nCheck them.\n"
	invoice     = "invoice-check"
	keyCSRF     = "X-CSRF-Token"
	keyBackend  = "backend"
	keyTokenID  = "token"
	keyError    = "error"
	keyLive     = "applied_live"
	provImport  = "imported"
)

// skillNotifier is a Notifier that records the notices the hub sends.
type skillNotifier struct {
	mu      sync.Mutex
	notices []hub.Notice
}

func (n *skillNotifier) PushKey() string { return "BPublicKey" }
func (n *skillNotifier) Test(context.Context, string) (notify.TestResult, error) {
	return notify.TestResult{}, nil
}

func (n *skillNotifier) Notify(nt hub.Notice) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.notices = append(n.notices, nt)
}

func (n *skillNotifier) got() []hub.Notice {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]hub.Notice(nil), n.notices...)
}

// skillEnv has alice agent admin of pc and bob of home.
type skillEnv struct {
	*agentEnv
	alice, bob *http.Client
	am, bm     me
}

func setupSkills(t *testing.T) *skillEnv {
	t.Helper()
	return setupSkillsAdmins(t, []string{userAlice + "=pc", userBob + "=" + backendHome})
}

// setupSkillsAdmins is setupSkills with agent.admins set to admins.
func setupSkillsAdmins(t *testing.T, admins []string) *skillEnv {
	t.Helper()
	e := setupAgentAdmins(t, admins)
	e.pc.Edit(func(a *agentcfgtest.Agent) { a.SeedSkillSamples() })
	se := &skillEnv{agentEnv: e, alice: client(t), bob: client(t)}
	se.am = login(t, e.hubEnv, se.alice)
	e.is.as("sub-bob", userBob, "family")
	se.bm = login(t, e.hubEnv, se.bob)
	return se
}

func raw(t *testing.T, c *http.Client, u, csrf string, body []byte) (int, []byte) {
	t.Helper()
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, u, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/octet-stream")
	if csrf != "" {
		req.Header.Set(keyCSRF, csrf)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func str(v any) string { s, _ := v.(string); return s }

func pathOf(list []any) string {
	m, _ := list[0].(map[string]any)
	return str(m["path"])
}

func TestSkillReadRoutes(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	base := e.url + "/api/agent/pc"
	c := e.alice

	var list []map[string]any
	if code := apiJSON(t, c, http.MethodGet, base+sk, "", nil, &list); code != http.StatusOK || len(list) != 5 {
		t.Fatalf("list = %d %v", code, list)
	}
	byName := map[string]map[string]any{}
	for _, r := range list {
		name, _ := r["name"].(string)
		byName[name] = r
	}
	rn := byName[relNotes]
	if rn["last_changed"] != "2026-11-28T09:30:00Z" || rn["path"] != "writing/release-notes" || rn["usage"] != float64(12) || byName["meeting-recap"]["source"] != "recap.skill.zip" {
		t.Fatalf("list row = %v", rn)
	}

	code, d, text := call(t, c, http.MethodGet, base+sk+"/"+relNotes, "", nil)
	files, _ := d["files"].([]any)
	if code != http.StatusOK || d["path"] != "writing/release-notes/SKILL.md" || d["deletable"] != true || d["editable"] != true || len(files) != 2 || d[keyScope] != scopeGlobal {
		t.Fatalf("detail = %d %s", code, text)
	}
	code, d, text = call(t, c, http.MethodGet, base+sk+"/demo-app-release?project=demo-app", "", nil)
	if code != http.StatusOK || d[keyScope] != keyProject || d[keyProject] != demoApp {
		t.Fatalf("project detail = %d %s", code, text)
	}
	code, d, text = call(t, c, http.MethodGet, base+sk+"/"+relNotes+"/file?path=scripts/check.sh", "", nil)
	if code != http.StatusOK || d["script"] != true || d["lang"] != "sh" || !strings.HasPrefix(str(d[fieldContent]), "#!/bin/sh") {
		t.Fatalf("file = %d %s", code, text)
	}
	for _, p := range []string{"", "../x", "/etc/passwd", "a/../b", "%2e%2e/x"} {
		if code, _, text := call(t, c, http.MethodGet, base+sk+"/"+relNotes+"/file?path="+p, "", nil); code != http.StatusBadRequest {
			t.Fatalf("path %q = %d %s", p, code, text)
		}
	}
	if code, _, _ := call(t, c, http.MethodGet, base+sk+"/nope", "", nil); code != http.StatusNotFound {
		t.Fatalf("unknown skill = %d", code)
	}
	if code, _, _ := call(t, c, http.MethodGet, base+sk+"/bad%20name", "", nil); code != http.StatusBadRequest {
		t.Fatalf("bad name = %d", code)
	}
	if code, _, _ := call(t, c, http.MethodGet, base+sk+"/"+relNotes+"/file?path=references/format.md&project=no%20slug", "", nil); code != http.StatusBadRequest {
		t.Fatalf("bad project = %d", code)
	}
}

func TestSkillWriteRoutes(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	base, c, csrf := e.url+"/api/agent/pc", e.alice, e.am.CSRF

	code, v, text := call(t, c, http.MethodPost, base+sk+"/validate", csrf, map[string]any{fieldName: invoice, fieldContent: invoiceMD})
	checks, _ := v["checks"].([]any)
	if code != http.StatusOK || v["ok"] != true || len(checks) != 5 || v["name"] != invoice {
		t.Fatalf("validate = %d %s", code, text)
	}
	if e.pc.Seen("POST /api/skills ") || len(e.pc.Skills) != 5 {
		t.Fatal("validate wrote")
	}
	if code, _, _ := call(t, c, http.MethodPost, base+sk+"/validate", csrf, map[string]any{fieldName: "Bad Name", fieldContent: invoiceMD}); code != http.StatusBadRequest {
		t.Fatalf("bad name validate = %d", code)
	}

	code, out, text := call(t, c, http.MethodPost, base+sk, csrf, map[string]any{fieldName: invoice, fieldContent: invoiceMD, "category": "finance", keyScope: scopeGlobal})
	if code != http.StatusOK || out[keyLive] != true {
		t.Fatalf("create = %d %s", code, text)
	}
	_, d, _ := call(t, c, http.MethodGet, base+sk+"/"+invoice, "", nil)
	if d["provenance"] != "agent" || d["category"] != "finance" {
		t.Fatalf("created = %v", d)
	}
	if code, _, _ := call(t, c, http.MethodPost, base+sk, csrf, map[string]any{fieldName: invoice, fieldContent: invoiceMD}); code != http.StatusBadRequest {
		t.Fatalf("duplicate create = %d", code)
	}
	if code, _, _ := call(t, c, http.MethodPost, base+sk, csrf, map[string]any{fieldName: "x-y", fieldContent: invoiceMD, keyScope: keyProject}); code != http.StatusBadRequest {
		t.Fatalf("project scope without project = %d", code)
	}
	if code, _, _ := call(t, c, http.MethodPost, base+sk, "", map[string]any{fieldName: "x-y", fieldContent: invoiceMD}); code != http.StatusForbidden {
		t.Fatalf("create without CSRF = %d", code)
	}

	md2 := strings.Replace(invoiceMD, "Check them.", "Check them twice.", 1)
	code, out, text = call(t, c, http.MethodPut, base+sk+"/"+invoice+"/content", csrf, map[string]any{fieldContent: md2})
	if code != http.StatusOK || out[keyLive] != true {
		t.Fatalf("save = %d %s", code, text)
	}
	if _, d, _ = call(t, c, http.MethodGet, base+sk+"/"+invoice, "", nil); d[fieldContent] != md2 {
		t.Fatalf("saved = %v", d)
	}
	if code, _, _ := call(t, c, http.MethodPut, base+sk+"/team-handbook/content", csrf, map[string]any{fieldContent: md2}); code != http.StatusConflict {
		t.Fatalf("save external = %d", code)
	}
	if code, _, _ := call(t, c, http.MethodPut, base+sk+"/bad%20name/content", csrf, map[string]any{fieldContent: md2}); code != http.StatusBadRequest {
		t.Fatalf("save bad name = %d", code)
	}

	code, out, text = call(t, c, http.MethodDelete, base+sk+"/"+invoice, csrf, nil)
	lines, hasLines := out["lines"].([]any)
	if code != http.StatusOK || out["ok"] != true || !hasLines || len(lines) != 0 || out[keyLive] != true {
		t.Fatalf("delete = %d %s", code, text)
	}
	if code, _, _ := call(t, c, http.MethodGet, base+sk+"/"+invoice, "", nil); code != http.StatusNotFound {
		t.Fatalf("deleted skill = %d", code)
	}
	if code, out, _ := call(t, c, http.MethodDelete, base+sk+"/github", csrf, nil); code != http.StatusConflict || !strings.Contains(str(out[keyError]), "Turn it off") {
		t.Fatalf("delete bundled = %d %v", code, out)
	}
}

func TestSkillExportIsAFileDownload(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	base := e.url + "/api/agent/pc" + sk + "/" + relNotes + "/export"
	resp, body := get(t, e.alice, base+"?format=zip")
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "application/zip" ||
		resp.Header.Get("Content-Disposition") != `attachment; filename="release-notes.zip"` || resp.Header.Get("X-Content-Type-Options") != nosniff {
		t.Fatalf("zip = %d %v", resp.StatusCode, resp.Header)
	}
	zr, err := zip.NewReader(strings.NewReader(body), int64(len(body)))
	if err != nil || len(zr.File) != 3 || zr.File[0].Name != "release-notes/SKILL.md" {
		t.Fatalf("zip body = %v %v", zr, err)
	}
	resp, body = get(t, e.alice, base+"?format=skill.md")
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/markdown") ||
		resp.Header.Get("Content-Disposition") != `attachment; filename="release-notes.skill.md"` || !strings.Contains(body, "<!-- talaria:file path=") {
		t.Fatalf("skill.md = %d %v %s", resp.StatusCode, resp.Header, body)
	}
	for _, q := range []string{"?format=tar", "", "?format=zip&project=bad%20slug"} {
		if resp, _ := get(t, e.alice, base+q); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("export %q = %d", q, resp.StatusCode)
		}
	}
	if resp, _ := get(t, e.alice, e.url+"/api/agent/pc"+sk+"/nope/export?format=zip"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("export unknown = %d", resp.StatusCode)
	}
	if resp, _ := get(t, e.alice, e.url+"/api/agent/pc"+sk+"/bad%20name/export?format=zip"); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("export bad name = %d", resp.StatusCode)
	}
}

func TestSkillImportFlow(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	base, c, csrf := e.url+"/api/agent/pc"+sk+"/import/", e.alice, e.am.CSRF

	code, b := raw(t, c, base+"preview?filename=invoice-check.skill.md", csrf, []byte(invoiceMD))
	var p map[string]any
	_ = json.Unmarshal(b, &p)
	if code != http.StatusOK || p["name"] != invoice || p["exists"] != false || p[keyTokenID] == "" || p["filename"] != "invoice-check.skill.md" {
		t.Fatalf("preview = %d %s", code, b)
	}
	scan, _ := p["scan"].(map[string]any)
	if scan["policy"] != "allow" {
		t.Fatalf("scan = %v", scan)
	}
	token := str(p[keyTokenID])
	code, out, text := call(t, c, http.MethodPost, base+pInstall, csrf, map[string]any{keyTokenID: token, keyScope: scopeGlobal, keyEnabled: false})
	if code != http.StatusOK || out["name"] != invoice || out[keyEnabled] != false || out[keyLive] != true {
		t.Fatalf("install = %d %s", code, text)
	}
	_, d, _ := call(t, c, http.MethodGet, e.url+"/api/agent/pc"+sk+"/"+invoice, "", nil)
	if d["provenance"] != provImport || d["source"] != "invoice-check.skill.md" || d["source_kind"] != "file" || d[keyEnabled] != false {
		t.Fatalf("installed = %v", d)
	}
	// A second preview of the same name says it exists, and discard drops it.
	_, b = raw(t, c, base+"preview?filename=again.skill.md", csrf, []byte(invoiceMD))
	_ = json.Unmarshal(b, &p)
	if p["exists"] != true {
		t.Fatalf("second preview = %s", b)
	}
	if code, out, _ := call(t, c, http.MethodPost, base+"discard", csrf, map[string]any{keyTokenID: p[keyTokenID]}); code != http.StatusOK || out["ok"] != true || len(e.pc.Quarantine) != 0 {
		t.Fatalf("discard = %d %v quarantine %d", code, out, len(e.pc.Quarantine))
	}
}

func TestSkillImportRefusals(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	base, c, csrf := e.url+"/api/agent/pc"+sk+"/import/", e.alice, e.am.CSRF
	for _, r := range []struct {
		name, query string
		body        []byte
		want        int
	}{
		{"no filename", "preview", []byte(invoiceMD), http.StatusBadRequest},
		{"path in filename", "preview?filename=..%2Fx.zip", []byte(invoiceMD), http.StatusBadRequest},
		{"empty body", "preview?filename=x.zip", nil, http.StatusBadRequest},
		{"not a skill", "preview?filename=x.skill.md", []byte("hello"), http.StatusBadRequest},
		{"wrong type", "preview?filename=x.txt", []byte(invoiceMD), http.StatusBadRequest},
		{"over 10 MB", "preview?filename=x.zip", bytes.Repeat([]byte("a"), 10<<20+1), http.StatusRequestEntityTooLarge},
	} {
		code, b := raw(t, c, base+r.query, csrf, r.body)
		if code != r.want {
			t.Fatalf("%s = %d %s", r.name, code, b)
		}
	}
	if code, _ := raw(t, c, base+"preview?filename=x.skill.md", "", []byte(invoiceMD)); code != http.StatusForbidden {
		t.Fatalf("preview without CSRF = %d", code)
	}
	// A skill the scan blocks never installs.
	block := "---\nname: bad-one\ndescription: bad.\n---\n\n" + agentcfgtest.BlockMarker + "\n"
	_, b := raw(t, c, base+"preview?filename=bad.skill.md", csrf, []byte(block))
	var p map[string]any
	_ = json.Unmarshal(b, &p)
	if code, _, text := call(t, c, http.MethodPost, base+pInstall, csrf, map[string]any{keyTokenID: p[keyTokenID]}); code != http.StatusConflict {
		t.Fatalf("install blocked = %d %s", code, text)
	}
	for _, r := range []struct {
		path string
		body map[string]any
	}{
		{pInstall, map[string]any{keyTokenID: "bad token!"}},
		{pInstall, map[string]any{keyTokenID: ""}},
		{pInstall, map[string]any{keyTokenID: "abc", keyScope: nowhere}},
		{"discard", map[string]any{keyTokenID: "../x"}},
	} {
		if code, _, text := call(t, c, http.MethodPost, base+r.path, csrf, r.body); code != http.StatusBadRequest {
			t.Fatalf("%s %v = %d %s", r.path, r.body, code, text)
		}
	}
	if code, _, _ := call(t, c, http.MethodPost, base+pInstall, csrf, map[string]any{keyTokenID: "imp-expired"}); code != http.StatusNotFound {
		t.Fatalf("expired token = %d", code)
	}
}

func TestSkillDraft(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	base, c, csrf := e.url+"/api/agent/pc"+sk+"/draft", e.alice, e.am.CSRF
	code, out, text := call(t, c, http.MethodPost, base, csrf, map[string]any{keyRequest: "summarize my week"})
	if code != http.StatusOK || out["name"] != "weekly-summary" || out[fieldContent] != agentcfgtest.DraftSkillMD {
		t.Fatalf("draft = %d %s", code, text)
	}
	if len(e.pc.Skills) != 5 {
		t.Fatal("draft saved a skill")
	}
	for _, bad := range []string{"", strings.Repeat("x", 2001)} {
		if code, _, _ := call(t, c, http.MethodPost, base, csrf, map[string]any{keyRequest: bad}); code != http.StatusBadRequest {
			t.Fatalf("draft %d chars = %d", len(bad), code)
		}
	}
	e.pc.Edit(func(a *agentcfgtest.Agent) { a.DraftDown = true })
	if code, _, _ := call(t, c, http.MethodPost, base, csrf, map[string]any{keyRequest: "x"}); code != http.StatusBadGateway {
		t.Fatalf("draft with no model = %d", code)
	}
}

// Every skill route is for the backend's agent admins only.
func TestSkillRoutesRefuseNonAdmins(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	// bob is admin of home, not of pc (and may not even use pc).
	base := e.url + "/api/agent/pc"
	for _, r := range []struct{ method, path string }{
		{http.MethodGet, sk + "/" + relNotes}, {http.MethodGet, sk + "/" + relNotes + "/file?path=scripts/check.sh"},
		{http.MethodPost, sk + "/validate"}, {http.MethodPost, sk}, {http.MethodPut, sk + "/" + relNotes + "/content"},
		{http.MethodDelete, sk + "/" + relNotes}, {http.MethodGet, sk + "/" + relNotes + "/export?format=zip"},
		{http.MethodPost, sk + "/import/preview?filename=x.zip"}, {http.MethodPost, sk + "/import/install"},
		{http.MethodPost, sk + "/import/discard"}, {http.MethodPost, sk + "/draft"}, {http.MethodPost, sk + "/" + relNotes + "/share"},
	} {
		code, _, _ := call(t, e.bob, r.method, base+r.path, e.bm.CSRF, map[string]any{fieldName: relNotes, fieldContent: invoiceMD, "to": userAlice})
		if code != http.StatusForbidden {
			t.Fatalf("bob %s %s = %d", r.method, r.path, code)
		}
	}
	if e.pc.Seen("POST ") || e.pc.Seen("PUT ") || e.pc.Seen("DELETE ") {
		t.Fatalf("a non-admin's request reached the agent: %v", e.pc.Paths)
	}
}

func TestSkillShareRecipients(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	var rs []map[string]any
	if code := apiJSON(t, e.alice, http.MethodGet, e.url+"/api/skill-shares/recipients", "", nil, &rs); code != http.StatusOK || len(rs) != 1 || rs[0]["name"] != userBob || rs[0]["label"] == "" {
		t.Fatalf("alice's recipients = %d %v", code, rs)
	}
	if code := apiJSON(t, e.bob, http.MethodGet, e.url+"/api/skill-shares/recipients", "", nil, &rs); code != http.StatusOK || len(rs) != 1 || rs[0]["name"] != userAlice {
		t.Fatalf("bob's recipients = %d %v", code, rs)
	}
	if resp, _ := get(t, client(t), e.url+"/api/skill-shares/recipients"); resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d", resp.StatusCode)
	}
}

// With agent.admins unset, only alice (the first user, so a hub admin) may
// change an agent, and bob has only his own backend. Both still take a share:
// a skill goes into the agent of the person who accepts it.
func TestSkillShareAcrossBackendsWithoutAgentAdmins(t *testing.T) {
	t.Parallel()
	e := setupSkillsAdmins(t, nil)
	var rs []map[string]any
	if code := apiJSON(t, e.alice, http.MethodGet, e.url+"/api/skill-shares/recipients", "", nil, &rs); code != http.StatusOK || len(rs) != 1 || rs[0]["name"] != userBob {
		t.Fatalf("alice's recipients = %d %v", code, rs)
	}
	if code := apiJSON(t, e.bob, http.MethodGet, e.url+"/api/skill-shares/recipients", "", nil, &rs); code != http.StatusOK || len(rs) != 1 || rs[0]["name"] != userAlice {
		t.Fatalf("bob's recipients = %d %v", code, rs)
	}
	var m struct {
		Admin    bool     `json:"agent_admin"`
		Backends []string `json:"skill_share_backends"`
	}
	if code := apiJSON(t, e.bob, http.MethodGet, e.url+"/api/me", "", nil, &m); code != http.StatusOK || m.Admin || len(m.Backends) != 1 || m.Backends[0] != backendHome {
		t.Fatalf("bob's me = %d %+v", code, m)
	}
	id := aliceShares(t, e, nil)
	// Bob does not use alice's backend, so it is no place to install.
	if code, _, _ := call(t, e.bob, http.MethodPost, e.url+"/api/skill-shares/"+id+"/accept", e.bm.CSRF, map[string]any{keyBackend: "pc"}); code != http.StatusForbidden {
		t.Fatalf("accept into alice's backend = %d", code)
	}
	acceptFlow(t, e, id)
	e.pc.Edit(func(a *agentcfgtest.Agent) {
		for _, s := range a.Skills {
			if s[fieldName] == invoice && s["source"] == userAlice {
				t.Errorf("the share reached the sender's agent: %v", s)
			}
		}
	})
}

// With agent.admins set, only the pairs it names take a share.
func TestSkillShareRecipientsKeepExplicitAdmins(t *testing.T) {
	t.Parallel()
	e := setupSkillsAdmins(t, []string{userAlice + "=pc"})
	var rs []map[string]any
	if code := apiJSON(t, e.alice, http.MethodGet, e.url+"/api/skill-shares/recipients", "", nil, &rs); code != http.StatusOK || len(rs) != 0 {
		t.Fatalf("alice's recipients = %d %v", code, rs)
	}
}

// aliceShares makes alice's invoice-check and shares it with bob.
func aliceShares(t *testing.T, e *skillEnv, mutate func(body *agentcfgtest.SkillBody)) string {
	t.Helper()
	base := e.url + "/api/agent/pc" + sk
	if code, _, text := call(t, e.alice, http.MethodPost, base, e.am.CSRF, map[string]any{fieldName: invoice, fieldContent: invoiceMD}); code != http.StatusOK {
		t.Fatalf("create = %d %s", code, text)
	}
	e.pc.Edit(func(a *agentcfgtest.Agent) {
		b := a.SkillBodies[invoice]
		b.Files = []agentcfgtest.SkillFile{{Path: "references/format.md", Content: "# Format\n"}, {Path: "scripts/run.sh", Content: "#!/bin/sh\necho hi\n", Exec: true}}
		if mutate != nil {
			mutate(b)
		}
	})
	code, out, text := call(t, e.alice, http.MethodPost, base+"/"+invoice+"/share", e.am.CSRF, map[string]any{"to": userBob, "note": "try this"})
	id, _ := out["id"].(string)
	if code != http.StatusOK || id == "" {
		t.Fatalf("share = %d %s", code, text)
	}
	return id
}

func TestSkillShareFlow(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	id := aliceShares(t, e, nil)

	ns := e.sink.got()
	if len(ns) != 1 || ns[0].Kind != hub.NoticeSkillShare || len(ns[0].Users) != 1 || ns[0].Users[0] != userBob || ns[0].Key != "skill_share:"+id ||
		ns[0].Detail != "alice shared Invoice check. Open Settings, Skills to review it." {
		t.Fatalf("notices = %+v", ns)
	}
	// Nothing touched bob's agent yet.
	if e.home.Seen("POST ") {
		t.Fatalf("a share reached the recipient's agent: %v", e.home.Paths)
	}

	var in []map[string]any
	if code := apiJSON(t, e.bob, http.MethodGet, e.url+"/api/skill-shares", "", nil, &in); code != http.StatusOK || len(in) != 1 {
		t.Fatalf("bob's shares = %d %v", code, in)
	}
	sh := in[0]
	files, _ := sh["files"].([]any)
	scripts, _ := sh["scripts"].([]any)
	if sh["id"] != id || sh["from"] != userAlice || sh["name"] != invoice || sh["label"] != "Invoice check" || sh["description"] != "Check invoices." || sh["note"] != "try this" ||
		sh["filename"] != "invoice-check.zip" || sh["created_at"] == "" || len(files) != 2 || len(scripts) != 1 || pathOf(scripts) != "scripts/run.sh" {
		t.Fatalf("share = %v", sh)
	}
	var mine []map[string]any
	if code := apiJSON(t, e.alice, http.MethodGet, e.url+"/api/skill-shares", "", nil, &mine); code != http.StatusOK || len(mine) != 0 || mine == nil {
		t.Fatalf("the sender sees %v", mine)
	}

	acceptFlow(t, e, id)
}

func acceptFlow(t *testing.T, e *skillEnv, id string) {
	t.Helper()
	var in []map[string]any
	// Preview goes to bob's own agent, as <name>.zip.
	code, p, text := call(t, e.bob, http.MethodPost, e.url+"/api/skill-shares/"+id+"/preview", e.bm.CSRF, map[string]any{keyBackend: backendHome})
	if code != http.StatusOK || p["name"] != invoice || p["filename"] != "invoice-check.zip" || p["exists"] != false || p[keyTokenID] == "" {
		t.Fatalf("preview = %d %s", code, text)
	}
	// Accept installs it off, from alice, and the share goes away. It takes
	// no token: the hub previews the stored share again itself.
	code, out, text := call(t, e.bob, http.MethodPost, e.url+"/api/skill-shares/"+id+"/accept", e.bm.CSRF, map[string]any{keyBackend: backendHome, keyScope: scopeGlobal})
	if code != http.StatusOK || out["name"] != invoice || out[keyEnabled] != false {
		t.Fatalf("accept = %d %s", code, text)
	}
	var d map[string]any
	e.home.Edit(func(a *agentcfgtest.Agent) {
		for _, s := range a.Skills {
			if s[fieldName] == invoice {
				d = s
			}
		}
	})
	if d["provenance"] != provImport || d["source"] != userAlice || d["source_kind"] != roleUser || d[keyEnabled] != false {
		t.Fatalf("installed = %v", d)
	}
	_ = apiJSON(t, e.bob, http.MethodGet, e.url+"/api/skill-shares", "", nil, &in)
	if len(in) != 0 {
		t.Fatalf("the share stayed: %v", in)
	}
	if code, _, _ := call(t, e.bob, http.MethodPost, e.url+"/api/skill-shares/"+id+"/decline", e.bm.CSRF, nil); code != http.StatusNotFound {
		t.Fatalf("decline after accept = %d", code)
	}
}

func TestSkillShareAcceptWithoutTokenPreviewsFirst(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	id := aliceShares(t, e, nil)
	code, out, text := call(t, e.bob, http.MethodPost, e.url+"/api/skill-shares/"+id+"/accept", e.bm.CSRF, map[string]any{keyBackend: backendHome})
	if code != http.StatusOK || out["name"] != invoice || out[keyEnabled] != false {
		t.Fatalf("accept = %d %s", code, text)
	}
	if len(e.home.Quarantine) != 0 {
		t.Fatal("a quarantine was left")
	}
}

// Accept never trusts a token from the client: it previews the stored share
// itself, so a token of some other import cannot ride in on a share.
func TestSkillShareAcceptIgnoresAClientToken(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	id := aliceShares(t, e, nil)
	other := "---\nname: other-one\ndescription: Something else.\n---\n\nBody\n"
	_, b := raw(t, e.bob, e.url+"/api/agent/home"+sk+"/import/preview?filename=other.skill.md", e.bm.CSRF, []byte(other))
	var p map[string]any
	_ = json.Unmarshal(b, &p)
	if str(p[keyTokenID]) == "" {
		t.Fatalf("preview other = %s", b)
	}
	code, out, text := call(t, e.bob, http.MethodPost, e.url+"/api/skill-shares/"+id+"/accept", e.bm.CSRF,
		map[string]any{keyBackend: backendHome, keyTokenID: p[keyTokenID], keyScope: scopeGlobal})
	if code != http.StatusOK || out["name"] != invoice || out[keyEnabled] != false {
		t.Fatalf("accept = %d %s", code, text)
	}
	if code, _, _ := call(t, e.bob, http.MethodGet, e.url+"/api/agent/home"+sk+"/other-one", "", nil); code != http.StatusNotFound {
		t.Fatalf("the client's token was installed: %d", code)
	}
}

func TestSkillShareAcceptRefusesABlockedScan(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	id := aliceShares(t, e, func(b *agentcfgtest.SkillBody) { b.Content += agentcfgtest.BlockMarker + "\n" })
	code, out, text := call(t, e.bob, http.MethodPost, e.url+"/api/skill-shares/"+id+"/accept", e.bm.CSRF, map[string]any{keyBackend: backendHome})
	if code != http.StatusConflict || out[keyError] == "" {
		t.Fatalf("accept blocked = %d %s", code, text)
	}
	var in []map[string]any
	_ = apiJSON(t, e.bob, http.MethodGet, e.url+"/api/skill-shares", "", nil, &in)
	if len(in) != 1 || len(e.home.Quarantine) != 0 {
		t.Fatalf("share %v, quarantine %d", in, len(e.home.Quarantine))
	}
}

func TestSkillShareDecline(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	id := aliceShares(t, e, nil)
	// The sender may not decline, preview or accept it for the recipient.
	for _, p := range []string{"/decline", "/preview", "/accept"} {
		if code, _, text := call(t, e.alice, http.MethodPost, e.url+"/api/skill-shares/"+id+p, e.am.CSRF, map[string]any{keyBackend: "pc"}); code != http.StatusNotFound {
			t.Fatalf("sender %s = %d %s", p, code, text)
		}
	}
	if code, _, _ := call(t, e.bob, http.MethodPost, e.url+"/api/skill-shares/"+id+"/decline", "", nil); code != http.StatusForbidden {
		t.Fatalf("decline without CSRF = %d", code)
	}
	if code, _ := raw(t, e.bob, e.url+"/api/skill-shares/"+id+"/decline", e.bm.CSRF, nil); code != http.StatusNoContent {
		t.Fatalf("decline = %d", code)
	}
	var in []map[string]any
	_ = apiJSON(t, e.bob, http.MethodGet, e.url+"/api/skill-shares", "", nil, &in)
	if len(in) != 0 {
		t.Fatalf("declined share stayed: %v", in)
	}
	if code, _, _ := call(t, e.bob, http.MethodPost, e.url+"/api/skill-shares/nope/decline", e.bm.CSRF, nil); code != http.StatusNotFound {
		t.Fatalf("decline unknown = %d", code)
	}
}

func TestSkillShareRefusals(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	url := e.url + "/api/agent/pc" + sk + "/" + relNotes + "/share"
	for _, r := range []struct {
		name string
		body map[string]any
		want int
	}{
		{"yourself", map[string]any{"to": userAlice}, http.StatusBadRequest},
		{"nobody", map[string]any{"to": "mallory"}, http.StatusNotFound},
		{"no one named", map[string]any{"to": ""}, http.StatusBadRequest},
		{"long note", map[string]any{"to": userBob, "note": strings.Repeat("x", 501)}, http.StatusBadRequest},
	} {
		if code, _, text := call(t, e.alice, http.MethodPost, url, e.am.CSRF, r.body); code != r.want {
			t.Fatalf("%s = %d %s", r.name, code, text)
		}
	}
	if code, _, _ := call(t, e.alice, http.MethodPost, e.url+"/api/agent/pc"+sk+"/nope/share", e.am.CSRF, map[string]any{"to": userBob}); code != http.StatusNotFound {
		t.Fatalf("share unknown skill = %d", code)
	}
	if code, _, _ := call(t, e.alice, http.MethodPost, e.url+"/api/agent/pc"+sk+"/bad%20name/share", e.am.CSRF, map[string]any{"to": userBob}); code != http.StatusBadRequest {
		t.Fatalf("share bad name = %d", code)
	}
	if n := len(e.sink.got()); n != 0 {
		t.Fatalf("%d notices for refused shares", n)
	}
	for i := range store.MaxPendingSkillShares {
		if _, err := e.store.AddSkillShare(context.Background(), store.SkillShare{From: "x", To: userBob, Name: "n" + string(rune('a'+i%26)), Filename: "n.zip", Bundle: []byte("z")}); err != nil {
			t.Fatal(err)
		}
	}
	if code, _, text := call(t, e.alice, http.MethodPost, url, e.am.CSRF, map[string]any{"to": userBob}); code != http.StatusConflict {
		t.Fatalf("share to a full inbox = %d %s", code, text)
	}
}

// The recipient must be an agent admin of the backend they preview or accept into.
func TestSkillShareNeedsAnAdminOfTheTargetBackend(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	id := aliceShares(t, e, nil)
	for _, p := range []string{"/preview", "/accept"} {
		// bob is no admin of pc.
		if code, _, text := call(t, e.bob, http.MethodPost, e.url+"/api/skill-shares/"+id+p, e.bm.CSRF, map[string]any{keyBackend: "pc"}); code != http.StatusForbidden {
			t.Fatalf("bob %s into pc = %d %s", p, code, text)
		}
		if code, _, _ := call(t, e.bob, http.MethodPost, e.url+"/api/skill-shares/"+id+p, e.bm.CSRF, map[string]any{keyBackend: nowhere}); code != http.StatusForbidden {
			t.Fatalf("bob %s into an unknown backend = %d", p, code)
		}
	}
	if e.pc.Seen("POST /api/skills/import") {
		t.Fatalf("the share reached an agent whose admin did not ask: %v", e.pc.Paths)
	}
}

func TestMeSaysWhetherSkillsCanBeShared(t *testing.T) {
	t.Parallel()
	e := setupSkills(t)
	var m map[string]any
	if code := apiJSON(t, e.alice, http.MethodGet, e.url+"/api/me", "", nil, &m); code != http.StatusOK || m["skill_shares"] != true {
		t.Fatalf("me = %d %v", code, m)
	}
	plain := setup(t)
	c := client(t)
	login(t, plain, c)
	_ = apiJSON(t, c, http.MethodGet, plain.url+"/api/me", "", nil, &m)
	if m["skill_shares"] == true {
		t.Fatalf("a hub without the share store says it shares: %v", m)
	}
}
