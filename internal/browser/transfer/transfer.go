// Package transfer moves files between the device and the browser
// extension for browser_upload and browser_download (docs/browser.md
// section 3.6). Firefox takes at most 1 MiB per native message from the
// host, so the bytes travel in chunks of ops the plugin cannot send itself:
// upload_begin, upload_chunk and upload for an upload, download,
// download_chunk and download_done for a download.
package transfer

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	// MaxFiles is the most files one upload sets.
	MaxFiles = 10
	// MaxFile is the largest file an upload reads (Gmail's limit for an
	// attachment is 25 MB).
	MaxFile = 25 << 20
	// MaxTotal caps the files of one upload together.
	MaxTotal = 50 << 20
	// MaxDownload is the largest file a download writes.
	MaxDownload = 50 << 20
	// ChunkSize is the raw size of one chunk: a multiple of 3, so the
	// base64 of the chunks joins into the base64 of the file, and its
	// base64 (512 KiB) leaves room in a 1 MiB native message.
	ChunkSize = 3 << 17
)

const keyUploadID = "upload_id"

// Caller sends one operation to the extension. *broker.Broker is one.
type Caller interface {
	Call(ctx context.Context, op string, args any) (json.RawMessage, error)
}

// RefusedError is an error the device chose (a path outside its folders, a file
// too large), reported with code refused.
type RefusedError struct{ Msg string }

func (e *RefusedError) Error() string { return e.Msg }

func refused(format string, a ...any) error { return &RefusedError{fmt.Sprintf(format, a...)} }

// Source is a file an upload reads.
type Source struct {
	File *os.File
	Size int64
	// Path is the path as the caller gave it, for messages.
	Path string
}

// Opener opens a file of an upload, checked against the device's folders.
type Opener func(path string) (Source, error)

// Creator creates the file a download writes. name is the file name the
// site gave (already cleaned); path is the caller's path, a directory or a
// file, or "". It returns the open file and its path as the caller sees it.
type Creator func(path, name string) (*os.File, string, error)

type uploadArgs struct {
	TabID int             `json:"tab_id"`
	Ref   string          `json:"ref"`
	Paths []string        `json:"paths"`
	Mode  string          `json:"mode,omitempty"`
	Guard json.RawMessage `json:"guard,omitempty"`
}

type fileMeta struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Size int64  `json:"size"`
}

func newID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// Upload runs a browser_upload: it opens each path, asks the extension to
// check the element and the approval (upload_begin), sends the bytes, and
// has the extension set the files (upload).
func Upload(ctx context.Context, c Caller, raw json.RawMessage, open Opener) (json.RawMessage, error) {
	var a uploadArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, refused("bad upload arguments: %v", err)
	}
	if len(a.Paths) == 0 || len(a.Paths) > MaxFiles {
		return nil, refused("give 1 to %d paths", MaxFiles)
	}
	var srcs []Source
	defer func() {
		for _, s := range srcs {
			_ = s.File.Close()
		}
	}()
	var total int64
	metas := make([]fileMeta, 0, len(a.Paths))
	for _, p := range a.Paths {
		s, err := open(p)
		if err != nil {
			return nil, err
		}
		srcs = append(srcs, s)
		if s.Size > MaxFile {
			return nil, refused("%s is %d bytes, over the %d byte limit of one file", p, s.Size, MaxFile)
		}
		total += s.Size
		if total > MaxTotal {
			return nil, refused("the files are over the %d byte limit of one upload", MaxTotal)
		}
		metas = append(metas, fileMeta{Name: filepath.Base(p), Type: typeOf(s), Size: s.Size})
	}
	id := newID()
	begin := map[string]any{keyUploadID: id, "tab_id": a.TabID, "ref": a.Ref, "files": metas, "mode": a.Mode}
	if len(a.Guard) > 0 {
		begin["guard"] = a.Guard
	}
	if _, err := c.Call(ctx, "upload_begin", begin); err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			_, _ = c.Call(context.WithoutCancel(ctx), "upload_abort", map[string]any{keyUploadID: id})
		}
	}()
	buf := make([]byte, ChunkSize)
	for i, s := range srcs {
		for off := int64(0); off < s.Size; {
			n, err := s.File.ReadAt(buf[:min(int64(ChunkSize), s.Size-off)], off)
			if n == 0 && err != nil {
				return nil, fmt.Errorf("read %s: %w", s.Path, err)
			}
			if _, err := c.Call(ctx, "upload_chunk", map[string]any{keyUploadID: id, "file": i, "offset": off,
				"data": base64.StdEncoding.EncodeToString(buf[:n])}); err != nil {
				return nil, err
			}
			off += int64(n)
		}
	}
	res, err := c.Call(ctx, "upload", map[string]any{keyUploadID: id})
	if err != nil {
		return nil, err
	}
	ok = true
	return res, nil
}

// typeOf is the file's MIME type from its name, else from its first bytes.
func typeOf(s Source) string {
	if t := mime.TypeByExtension(strings.ToLower(filepath.Ext(s.Path))); t != "" {
		// As a browser sets File.type: without parameters such as charset.
		if base, _, err := mime.ParseMediaType(t); err == nil {
			return base
		}
		return t
	}
	head := make([]byte, 512)
	n, _ := s.File.ReadAt(head, 0)
	if n == 0 {
		return "application/octet-stream"
	}
	return http.DetectContentType(head[:n])
}

type downloadArgs struct {
	TabID int             `json:"tab_id"`
	URL   string          `json:"url"`
	Path  string          `json:"path"`
	Guard json.RawMessage `json:"guard,omitempty"`
}

type downloadInfo struct {
	DownloadID string `json:"download_id"`
	Size       int64  `json:"size"`
	Type       string `json:"type"`
	Name       string `json:"name"`
	URL        string `json:"url"`
	Status     int    `json:"status"`
}

type chunk struct {
	Data string `json:"data"`
}

// Download runs a browser_download: the extension fetches a file the
// page links to with the user's cookies (download), and the device pulls
// it in chunks and writes it.
func Download(ctx context.Context, c Caller, raw json.RawMessage, create Creator) (json.RawMessage, error) {
	var a downloadArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, refused("bad download arguments: %v", err)
	}
	req := map[string]any{"tab_id": a.TabID, "url": a.URL, "max_bytes": MaxDownload}
	if len(a.Guard) > 0 {
		req["guard"] = a.Guard
	}
	res, err := c.Call(ctx, "download", req)
	if err != nil {
		return nil, err
	}
	var info downloadInfo
	if err := json.Unmarshal(res, &info); err != nil || info.DownloadID == "" {
		return nil, fmt.Errorf("download: bad answer from the extension: %.200s", res)
	}
	defer func() {
		_, _ = c.Call(context.WithoutCancel(ctx), "download_done", map[string]any{"download_id": info.DownloadID})
	}()
	if info.Size > MaxDownload {
		return nil, refused("the file is %d bytes, over the %d byte limit", info.Size, MaxDownload)
	}
	f, where, err := create(a.Path, CleanName(info.Name))
	if err != nil {
		return nil, err
	}
	keep := false
	defer func() {
		_ = f.Close()
		if !keep {
			_ = os.Remove(f.Name())
		}
	}()
	for off := int64(0); off < info.Size; {
		n := min(int64(ChunkSize), info.Size-off)
		res, err := c.Call(ctx, "download_chunk", map[string]any{"download_id": info.DownloadID, "offset": off, "length": n})
		if err != nil {
			return nil, err
		}
		var ch chunk
		if err := json.Unmarshal(res, &ch); err != nil {
			return nil, fmt.Errorf("download_chunk: %w", err)
		}
		data, err := base64.StdEncoding.DecodeString(ch.Data)
		if err != nil || int64(len(data)) != n {
			return nil, fmt.Errorf("download_chunk at %d: got %d bytes, want %d", off, len(data), n)
		}
		if _, err := f.Write(data); err != nil {
			return nil, fmt.Errorf("write %s: %w", where, err)
		}
		off += n
	}
	if err := f.Sync(); err != nil {
		return nil, fmt.Errorf("write %s: %w", where, err)
	}
	keep = true
	return json.Marshal(map[string]any{"path": where, "size": info.Size, "type": info.Type, "url": info.URL,
		"status": info.Status, "name": filepath.Base(where)})
}

// CleanName makes a site's file name safe as one path element.
func CleanName(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.Trim(strings.TrimSpace(name), ".")
	for len(name) > 200 {
		_, size := utf8.DecodeLastRuneInString(name)
		name = name[:len(name)-size]
	}
	if name == "" {
		return "download"
	}
	return name
}

// CreateIn creates name in dir without replacing a file: "a.pdf" becomes
// "a (1).pdf" when "a.pdf" exists. dir must already be checked.
func CreateIn(dir, name string) (*os.File, error) {
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 1000; i++ {
		n := name
		if i > 0 {
			n = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		f, err := os.OpenFile(filepath.Join(dir, n), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	return nil, refused("%s: too many files with that name", name)
}
