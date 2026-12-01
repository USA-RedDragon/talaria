package transfer_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/internal/browser/transfer"
)

type meta struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type extArgs struct {
	Files  []meta `json:"files"`
	File   int    `json:"file"`
	Offset int    `json:"offset"`
	Length int    `json:"length"`
	Data   string `json:"data"`
}

// fakeExt is the extension's side of the transfer ops.
type fakeExt struct {
	ops     []string
	files   map[int][]byte
	meta    []meta
	refuse  string
	payload []byte
	maxSeen int
}

const (
	opBegin  = "upload_begin"
	fallback = "download"
)

var errOrder = errors.New("out of order")

func (f *fakeExt) Call(_ context.Context, op string, args any) (json.RawMessage, error) {
	f.ops = append(f.ops, op)
	raw, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	f.maxSeen = max(f.maxSeen, len(raw))
	var a extArgs
	if err := json.Unmarshal(raw, &a); err != nil {
		return nil, err
	}
	switch op {
	case opBegin:
		if f.refuse != "" {
			return nil, errors.New(f.refuse) //nolint:err113 // the extension's words
		}
		f.meta, f.files = a.Files, map[int][]byte{}
	case "upload_chunk":
		data, err := base64.StdEncoding.DecodeString(a.Data)
		if err != nil {
			return nil, err
		}
		if a.Offset != len(f.files[a.File]) {
			return nil, errOrder
		}
		f.files[a.File] = append(f.files[a.File], data...)
	case "upload":
		return json.RawMessage(`{"uploaded": true}`), nil
	case "download":
		return json.Marshal(map[string]any{"download_id": "d1", "size": len(f.payload), "name": "../../etc/pass:wd",
			"type": "text/plain", "url": "https://x/y", "status": 200})
	case "download_chunk":
		return json.Marshal(map[string]string{"data": base64.StdEncoding.EncodeToString(f.payload[a.Offset : a.Offset+a.Length])})
	}
	return json.RawMessage(`{}`), nil
}

func uploadArgs(t *testing.T, paths ...string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(struct {
		TabID int      `json:"tab_id"`
		Ref   string   `json:"ref"`
		Paths []string `json:"paths"`
	}{1, "e1", paths})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func opener(t *testing.T) transfer.Opener {
	t.Helper()
	return func(p string) (transfer.Source, error) {
		f, err := os.Open(p) //nolint:gosec // test files
		if err != nil {
			return transfer.Source{}, err
		}
		fi, err := f.Stat()
		if err != nil {
			return transfer.Source{}, err
		}
		return transfer.Source{File: f, Size: fi.Size(), Path: p}, nil
	}
}

func TestUploadSendsChunksUnderTheNativeMessageLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	big := bytes.Repeat([]byte("abcdefgh"), 400_000) // 3.2 MB
	if err := os.WriteFile(filepath.Join(dir, "big.bin"), big, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	ext := &fakeExt{}
	raw := uploadArgs(t, filepath.Join(dir, "a.txt"), filepath.Join(dir, "big.bin"))
	if _, err := transfer.Upload(t.Context(), ext, raw, opener(t)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ext.files[1], big) || string(ext.files[0]) != "hi" {
		t.Fatalf("the extension got %d and %d bytes", len(ext.files[0]), len(ext.files[1]))
	}
	if ext.maxSeen >= 1<<20 {
		t.Errorf("a message was %d bytes, over Firefox's 1 MiB", ext.maxSeen)
	}
	if ext.meta[0].Type != "text/plain" || ext.meta[1].Name != "big.bin" {
		t.Errorf("file meta = %v", ext.meta)
	}
	if ext.ops[0] != opBegin || ext.ops[len(ext.ops)-1] != "upload" {
		t.Errorf("ops = %v", ext.ops)
	}
}

func TestUploadRefusedBeforeAnyBytesMove(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(p, []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	ext := &fakeExt{refuse: "upload_begin: needs the user's approval"}
	if _, err := transfer.Upload(t.Context(), ext, uploadArgs(t, p), opener(t)); err == nil {
		t.Fatal("no error")
	}
	if strings.Join(ext.ops, " ") != opBegin {
		t.Errorf("ops = %v", ext.ops)
	}
	var re *transfer.RefusedError
	if _, err := transfer.Upload(t.Context(), &fakeExt{}, uploadArgs(t), opener(t)); !errors.As(err, &re) {
		t.Errorf("no paths: err = %v", err)
	}
}

func TestDownloadWritesWithoutReplacing(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	payload := bytes.Repeat([]byte("z"), transfer.ChunkSize*2+5)
	create := func(_, name string) (*os.File, string, error) {
		f, err := transfer.CreateIn(dir, name)
		if err != nil {
			return nil, "", err
		}
		return f, f.Name(), nil
	}
	for i, want := range []string{"pass_wd", "pass_wd (1)"} {
		ext := &fakeExt{payload: payload}
		res, err := transfer.Download(t.Context(), ext, json.RawMessage(`{"tab_id": 1, "url": "https://x/y"}`), create)
		if err != nil {
			t.Fatal(err)
		}
		var out struct{ Path string }
		if err := json.Unmarshal(res, &out); err != nil {
			t.Fatal(err)
		}
		if filepath.Base(out.Path) != want {
			t.Errorf("download %d went to %s, want %s", i, out.Path, want)
		}
		got, _ := os.ReadFile(out.Path)
		if !bytes.Equal(got, payload) {
			t.Errorf("download %d wrote %d bytes", i, len(got))
		}
		if ext.ops[len(ext.ops)-1] != "download_done" {
			t.Errorf("ops = %v", ext.ops)
		}
	}
}

func TestCleanName(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"": fallback, "..": fallback, "a/b\\c.pdf": "c.pdf", "x\x01y": "x_y", ".x.": "x"} {
		if got := transfer.CleanName(in); got != want {
			t.Errorf("CleanName(%q) = %q, want %q", in, got, want)
		}
	}
}
