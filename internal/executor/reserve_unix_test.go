//go:build unix

package executor_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/executor"
)

// The test file system: a small tmpfs the test mounts in a user and mount
// namespace of its own (unshare -Urm: no root, no install). The test binary
// runs again inside it, with fullFSEnv set to the mount point.
const fullFSEnv = "TALARIA_FULLFS_DIR"

// onFullFS runs the calling test again inside a namespace with a 1 MiB
// tmpfs and returns "" in the parent (the test is over) or the mount point
// in the child.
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
	script := `mount -t tmpfs -o size=1m,nr_inodes=4096 tmpfs "$M" && exec "$@"`
	cmd := exec.CommandContext(t.Context(), "unshare", "-Urm", "sh", "-c", script, "sh", exe, "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), fullFSEnv+"="+mnt, "M="+mnt)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if strings.Contains(string(out), "Operation not permitted") || strings.Contains(string(out), "unshare failed") {
			t.Skipf("cannot make a small file system here: %s", out)
		}
		t.Fatalf("inside the small file system: %v\n%s", err, out)
	}
	return ""
}

// fill writes until the file system answers ENOSPC.
func fill(t *testing.T, dir string) {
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
				t.Fatalf("fill: %v", err)
			}
			return
		}
	}
}

func runOne(t *testing.T, sp *executor.Spool, cmd string) (executor.Result, string, error) {
	t.Helper()
	var c collector
	p, err := sp.Start("c1", "sh", executor.Request{Cmd: cmd, Cwd: "/", Timeout: 20 * time.Second}, c.write)
	if err != nil {
		return executor.Result{}, "", err
	}
	res := waitResult(t, p)
	p.Forget()
	return res, c.String(), nil
}

// A full disk is what stopped every command: the spool could not make the
// command's folder or write its spec.
func TestSpoolRunsOnFullDisk(t *testing.T) {
	t.Parallel()
	mnt := onFullFS(t)
	if mnt == "" {
		return
	}
	sp := newSpool(t, filepath.Join(mnt, "commands"), nil)
	sp.Reserve(2, 128<<10)
	fill(t, mnt)
	res, out, err := runOne(t, sp, "echo still here")
	if err != nil {
		t.Fatalf("command on a full disk: %v", err)
	}
	if res.Code != 0 || strings.TrimSpace(out) != "still here" {
		t.Fatalf("result %+v output %q", res, out)
	}
}

// Without slots the same disk refuses the command, so the test above
// proves the slots and not a roomy file system.
func TestSpoolFullDiskWithoutSlotsFails(t *testing.T) {
	t.Parallel()
	mnt := onFullFS(t)
	if mnt == "" {
		return
	}
	sp := newSpool(t, filepath.Join(mnt, "commands"), nil)
	fill(t, mnt)
	if _, _, err := runOne(t, sp, "echo x"); err == nil || !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("want ENOSPC, got %v", err)
	}
}

// Slots are spent one per command and made again once the disk has room.
func TestSpoolSlotsRefill(t *testing.T) {
	t.Parallel()
	mnt := onFullFS(t)
	if mnt == "" {
		return
	}
	sp := newSpool(t, filepath.Join(mnt, "commands"), nil)
	sp.Reserve(3, 64<<10)
	if n := sp.Slots(); n != 3 {
		t.Fatalf("slots %d", n)
	}
	fill(t, mnt)
	if _, _, err := runOne(t, sp, "true"); err != nil {
		t.Fatal(err)
	}
	if n := sp.Slots(); n != 2 {
		t.Fatalf("slots after a command on a full disk %d, want 2", n)
	}
	if err := os.Remove(filepath.Join(mnt, "fill")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runOne(t, sp, "true"); err != nil {
		t.Fatal(err)
	}
	if n := sp.Slots(); n != 3 {
		t.Fatalf("slots after space came back %d, want 3", n)
	}
	// The spool leaves the pool alone when it adopts commands.
	if got := sp.Adoptable(); len(got) != 0 {
		t.Fatalf("adoptable %+v", got)
	}
	if n := sp.Slots(); n != 3 {
		t.Fatalf("slots after Adoptable %d, want 3", n)
	}
}
