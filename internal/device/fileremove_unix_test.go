//go:build unix

package device_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/USA-RedDragon/talaria/protocol"
)

const (
	fullFSEnv = "TALARIA_FULLFS_DIR"
	// aliceHome is the home folder the test options give the device.
	aliceHome = "/home/alice"
)

// onFullFS runs the calling test again inside a user and mount namespace
// with a 1 MiB tmpfs (no root, nothing installed) and returns "" in the
// parent, or the mount point in the child.
func onFullFS(t *testing.T) string {
	t.Helper()
	if dir := os.Getenv(fullFSEnv); dir != "" {
		return dir
	}
	if _, err := exec.LookPath("unshare"); err != nil {
		t.Skip("no unshare to make a small file system")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	mnt := filepath.Join(t.TempDir(), "mnt")
	if err := os.Mkdir(mnt, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "unshare", "-Urm", "sh", "-c", `mount -t tmpfs -o size=1m,nr_inodes=4096 tmpfs "$M" && exec "$@"`,
		"sh", exe, "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), fullFSEnv+"="+mnt, "M="+mnt)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if strings.Contains(string(out), "Operation not permitted") {
			t.Skipf("cannot make a small file system here: %s", out)
		}
		t.Fatalf("inside the small file system: %v\n%s", err, out)
	}
	return ""
}

func fillFS(t *testing.T, dir string) {
	t.Helper()
	f, err := os.Create(filepath.Join(dir, "fill"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	buf := make([]byte, 4096)
	for {
		if _, err := f.Write(buf); err != nil {
			if !errors.Is(err, syscall.ENOSPC) {
				t.Fatal(err)
			}
			return
		}
	}
}

func (fc *fileConn) remove(path string) protocol.FileResult {
	fc.t.Helper()
	fc.send(protocol.FileRemove{Type: protocol.TypeFileRemove, ID: fileTestID, Path: path})
	_, res, ok := fc.next()
	if !ok {
		fc.t.FailNow()
	}
	return res
}

// With the disk full no new folder can be made, yet a file_remove takes
// away what the chat made, and so frees the space.
func TestFileRemoveOnFullDisk(t *testing.T) {
	t.Parallel()
	mnt := onFullFS(t)
	if mnt == "" {
		return
	}
	root, err := filepath.EvalSymlinks(mnt)
	if err != nil {
		t.Fatal(err)
	}
	work := filepath.Join(root, "work")
	if err := os.MkdirAll(filepath.Join(work, "build", "deep"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(work, "build", "deep", "obj"), make([]byte, 100<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	fillFS(t, root)
	if err := os.Mkdir(filepath.Join(root, "new"), 0o700); err == nil {
		// tmpfs makes folders without blocks; a file proves the disk is full.
		if err := os.WriteFile(filepath.Join(root, "new", "f"), make([]byte, 4096), 0o600); err == nil {
			t.Fatal("the disk is not full")
		}
	}
	withCapDevice(t, root, []string{protocol.CapabilityFileRead, protocol.CapabilityFileRemove}, func(fc *fileConn) {
		if res := fc.remove(filepath.Join(work, "build")); !res.OK {
			t.Fatalf("remove on a full disk: %+v", res)
		}
		if _, err := os.Lstat(filepath.Join(work, "build")); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("still there: %v", err)
		}
		// Gone already is done, not an error.
		if res := fc.remove(filepath.Join(work, "build")); !res.OK {
			t.Fatalf("second remove: %+v", res)
		}
		if err := os.WriteFile(filepath.Join(root, "after"), make([]byte, 4096), 0o600); err != nil {
			t.Fatalf("space was not freed: %v", err)
		}
	})
}

func TestFileRemoveRefusals(t *testing.T) {
	t.Parallel()
	root := realRoot(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "x"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	withCapDevice(t, root, []string{protocol.CapabilityFileRead, protocol.CapabilityFileRemove}, func(fc *fileConn) {
		for name, p := range map[string]string{
			"a root":          root,
			"outside":         filepath.Join(outside, "x"),
			"relative":        "work",
			"the filesystem":  "/",
			"through a link":  filepath.Join(link, "x"),
			"not clean":       root + "/a/../b",
			"the home folder": aliceHome,
		} {
			res := fc.remove(p)
			if res.OK || res.Code != protocol.FileRefused {
				t.Errorf("%s (%s): %+v", name, p, res)
			}
		}
		if _, err := os.Stat(filepath.Join(outside, "x")); err != nil {
			t.Fatalf("a refused remove took the file: %v", err)
		}
		// A link itself is removed, not what it points to.
		if res := fc.remove(link); !res.OK {
			t.Fatalf("remove a link: %+v", res)
		}
		if _, err := os.Stat(filepath.Join(outside, "x")); err != nil {
			t.Fatalf("the link's target went: %v", err)
		}
	})
}

// An older plugin that did not negotiate file_remove is refused.
func TestFileRemoveNeedsCapability(t *testing.T) {
	t.Parallel()
	root := realRoot(t)
	p := filepath.Join(root, "f")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	withFileDevice(t, root, func(fc *fileConn) {
		if res := fc.remove(p); res.OK || res.Code != protocol.FileRefused {
			t.Errorf("without the capability: %+v", res)
		}
	})
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
}
