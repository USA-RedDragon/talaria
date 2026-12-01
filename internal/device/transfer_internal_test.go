//go:build unix

package device

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/USA-RedDragon/talaria/internal/allowlist"
	"github.com/USA-RedDragon/talaria/internal/browser/transfer"
)

func TestTransferFilesStayInTheDeviceFolders(t *testing.T) {
	t.Parallel()
	root, outside := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "Downloads"), 0o700); err != nil {
		t.Fatal(err)
	}
	allow, err := allowlist.New([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	root = allow.Roots()[0]
	c := &Client{opts: Options{Allow: allow}}
	var refused *transfer.RefusedError

	cases := []struct{ path, want string }{
		{"", filepath.Join(root, "Downloads", "a.pdf")},
		{"", filepath.Join(root, "Downloads", "a (1).pdf")},
		{root, filepath.Join(root, "a.pdf")},
		{filepath.Join(root, "named.txt"), filepath.Join(root, "named.txt")},
	}
	for _, tc := range cases {
		f, where, err := c.downloadFile(tc.path, "a.pdf")
		if err != nil {
			t.Fatalf("downloadFile(%q): %v", tc.path, err)
		}
		_ = f.Close()
		if where != tc.want {
			t.Errorf("downloadFile(%q) = %s, want %s", tc.path, where, tc.want)
		}
	}
	for _, p := range []string{filepath.Join(outside, "x"), outside, "rel/x", filepath.Join(root, "nope", "x")} {
		if _, _, err := c.downloadFile(p, "a.pdf"); !errors.As(err, &refused) {
			t.Errorf("downloadFile(%q): err = %v, want a refusal", p, err)
		}
	}

	in := filepath.Join(root, "in.txt")
	if err := os.WriteFile(in, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := c.uploadSource(in)
	if err != nil || src.Size != 1 {
		t.Fatalf("uploadSource(%s) = %+v, %v", in, src, err)
	}
	_ = src.File.Close()
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(filepath.Join(outside, "secret"), link); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{filepath.Join(outside, "secret"), link, filepath.Join(root, "missing")} {
		if _, err := c.uploadSource(p); !errors.As(err, &refused) {
			t.Errorf("uploadSource(%q): err = %v, want a refusal", p, err)
		}
	}
}
