package agentcfg

import (
	"archive/zip"
	"bytes"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
)

// Limits of a skill bundle the hub reads itself (a share it stored).
const (
	skillFile         = "SKILL.md"
	maxBundleFiles    = 200
	maxBundleUnpacked = 50 << 20
	maxScriptShown    = 64 << 10
)

// FileInfo is a linked file of a skill.
type FileInfo struct {
	Path   string `json:"path"`
	Size   int    `json:"size"`
	Script bool   `json:"script"`
}

// ScriptInfo is a script of a skill, shown in full (cut at 64 KB) so a
// person reads it before they install.
type ScriptInfo struct {
	Path    string `json:"path"`
	Lines   int    `json:"lines"`
	Content string `json:"content"`
}

// BundleInfo is what a skill zip holds, as the hub reads it without the
// agent: the front matter's name and description, the linked files and the
// scripts. Nothing in it is executed.
type BundleInfo struct {
	Name        string
	Description string
	Files       []FileInfo
	Scripts     []ScriptInfo
}

// ReadBundle reads a zip as ExportSkill makes it: <name>/SKILL.md and the
// linked files beside it. Entries with an unsafe path, and links, are
// skipped; a zip with no SKILL.md, too many files or too much data is not a
// bundle.
func ReadBundle(data []byte) (BundleInfo, error) {
	var out BundleInfo
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return out, errors.New("not a zip archive")
	}
	if len(zr.File) > maxBundleFiles {
		return out, errors.New("too many files")
	}
	var total uint64
	for _, f := range zr.File {
		total += f.UncompressedSize64
	}
	if total > maxBundleUnpacked {
		return out, errors.New("too much data")
	}
	skillPath := ""
	for _, f := range zr.File {
		if p := f.Name; !f.FileInfo().IsDir() && (p == skillFile || (path.Base(p) == skillFile && strings.Count(p, "/") == 1)) {
			skillPath = p
			break
		}
	}
	if skillPath == "" {
		return out, errors.New("no SKILL.md")
	}
	prefix := strings.TrimSuffix(skillPath, skillFile)
	for _, f := range zr.File {
		rel, ok := strings.CutPrefix(f.Name, prefix)
		if !ok || f.FileInfo().IsDir() || !safeRel(rel) || f.Mode()&0o170000 == 0o120000 {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return out, err
		}
		b, err := io.ReadAll(io.LimitReader(rc, maxBundleUnpacked))
		_ = rc.Close()
		if err != nil {
			return out, err
		}
		if rel == skillFile {
			out.Name, out.Description = frontMatterNameAndDescription(string(b))
			continue
		}
		script := strings.HasPrefix(rel, "scripts/") || f.Mode()&0o111 != 0 || bytes.HasPrefix(b, []byte("#!"))
		out.Files = append(out.Files, FileInfo{Path: rel, Size: len(b), Script: script})
		if script {
			text := string(b)
			lines := strings.Count(text, "\n")
			if text != "" && !strings.HasSuffix(text, "\n") {
				lines++
			}
			if len(text) > maxScriptShown {
				text = text[:maxScriptShown]
			}
			out.Scripts = append(out.Scripts, ScriptInfo{Path: rel, Lines: lines, Content: text})
		}
	}
	slices.SortFunc(out.Files, func(a, b FileInfo) int { return strings.Compare(a.Path, b.Path) })
	slices.SortFunc(out.Scripts, func(a, b ScriptInfo) int { return strings.Compare(a.Path, b.Path) })
	if out.Files == nil {
		out.Files = []FileInfo{}
	}
	if out.Scripts == nil {
		out.Scripts = []ScriptInfo{}
	}
	return out, nil
}

// safeRel reports whether p is a clean relative path with no "..".
func safeRel(p string) bool {
	return p != "" && !strings.HasPrefix(p, "/") && !strings.Contains(p, "\\") && path.Clean(p) == p && !slices.Contains(strings.Split(p, "/"), "..")
}

// frontMatterNameAndDescription reads the name and description keys of a
// SKILL.md's front matter.
func frontMatterNameAndDescription(content string) (name, desc string) {
	rest, ok := strings.CutPrefix(content, "---\n")
	if !ok {
		return "", ""
	}
	head, _, ok := strings.Cut(rest, "\n---")
	if !ok {
		return "", ""
	}
	for _, line := range strings.Split(head, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch strings.TrimSpace(k) {
		case fieldName:
			name = v
		case "description":
			desc = v
		}
	}
	return name, desc
}
