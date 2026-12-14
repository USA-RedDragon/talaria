//go:build linux

package fstrack_test

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/fstrack"
	"golang.org/x/sys/unix"
)

// helperEnv makes the test binary act as a helper program inside a
// watched cgroup instead of running tests.
const helperEnv = "FSTRACK_TEST_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) != "" {
		if err := helper(os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func helper(args []string) error {
	switch args[0] {
	case "threads":
		// Each goroutine holds its own OS thread, so the files come from
		// distinct threads of one process.
		n, _ := strconv.Atoi(args[2])
		per, _ := strconv.Atoi(args[3])
		var wg sync.WaitGroup
		errs := make(chan error, n)
		for i := range n {
			wg.Go(func() {
				runtime.LockOSThread()
				for j := range per {
					f, err := os.Create(filepath.Join(args[1], fmt.Sprintf("t%d-%d", i, j))) //nolint:gosec // the test's own folder
					if err != nil {
						errs <- err
						return
					}
					_ = f.Close()
				}
			})
		}
		wg.Wait()
		close(errs)
		return <-errs
	case "tmpfile":
		fd, err := unix.Open(args[1], unix.O_TMPFILE|unix.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		defer unix.Close(fd)
		return unix.Linkat(unix.AT_FDCWD, fmt.Sprintf("/proc/self/fd/%d", fd), unix.AT_FDCWD,
			filepath.Join(args[1], args[2]), unix.AT_SYMLINK_FOLLOW) //nolint:gosec // the test's own folder
	case "socket":
		ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: args[1], Net: "unix"})
		if err != nil {
			return err
		}
		ln.SetUnlinkOnClose(false)
		return ln.Close()
	case "exchange":
		return unix.Renameat2(unix.AT_FDCWD, args[1], unix.AT_FDCWD, args[2], unix.RENAME_EXCHANGE)
	}
	return fmt.Errorf("unknown helper %q", args[0])
}

type rig struct {
	t    *testing.T
	c    *fstrack.Client
	base string
	work string
}

const cgroupRoot = "/sys/fs/cgroup"

func needRoot(t *testing.T, mode string) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root and a kernel with BPF: go test -c -o fstrack.test ./internal/fstrack && sudo ./fstrack.test -test.run Integration")
	}
	if mode == fstrack.ModeLSM && !fstrack.BPFLSMActive("") {
		t.Skip("the kernel does not run the bpf LSM (no bpf in /sys/kernel/security/lsm)")
	}
}

func newRig(t *testing.T, mode string) *rig {
	t.Helper()
	needRoot(t, mode)
	src, err := fstrack.Load(fstrack.LoadOptions{Mode: mode, RingSize: 16 << 20})
	if err != nil {
		t.Fatalf("load %s: %v", mode, err)
	}
	srv := fstrack.NewServer(src, fstrack.ServerOptions{Version: "test"})
	ctx, cancel := context.WithCancel(context.Background())
	go srv.Run(ctx)
	t.Cleanup(cancel)
	a, b := net.Pipe()
	go srv.ServeConn(ctx, b, 0)
	c, err := fstrack.NewClient(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if c.Mode() != mode {
		t.Fatalf("mode = %q, want %q", c.Mode(), mode)
	}
	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	base := "/talaria-fstrack-test-" + hex.EncodeToString(rnd[:])
	if err := os.Mkdir(cgroupRoot+base, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { removeCgroups(t, cgroupRoot+base) })
	work := t.TempDir()
	return &rig{t: t, c: c, base: base, work: work}
}

// removeCgroups removes the test cgroups, deepest first.
func removeCgroups(t *testing.T, dir string) {
	t.Helper()
	var dirs []string
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			dirs = append(dirs, p)
		}
		return nil
	})
	slices.Reverse(dirs)
	for _, d := range dirs {
		for range 50 {
			if err := os.Remove(d); err == nil || os.IsNotExist(err) {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

// scope makes a cgroup under the test's own and returns its path.
func (r *rig) scope(name string) string {
	r.t.Helper()
	cg := r.base + "/" + name
	if err := os.MkdirAll(cgroupRoot+cg, 0o755); err != nil {
		r.t.Fatal(err)
	}
	return cg
}

// in runs argv in the cgroup cg as uid (0 for root) and waits for it.
func (r *rig) in(cg string, uid int, env []string, argv ...string) {
	r.t.Helper()
	dir, err := os.Open(cgroupRoot + cg)
	if err != nil {
		r.t.Fatal(err)
	}
	defer dir.Close()
	cmd := exec.Command(argv[0], argv[1:]...) //nolint:gosec,noctx // the test's own programs
	cmd.Dir = r.work
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: int(dir.Fd())}
	if uid != 0 {
		cmd.SysProcAttr.Credential = &syscall.Credential{Uid: uint32(uid), Gid: uint32(uid)} //nolint:gosec // test uids
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		r.t.Fatalf("%q: %v\n%s", argv, err, out)
	}
}

func (r *rig) sh(cg string, script string) { r.in(cg, 0, nil, "/bin/sh", "-c", script) }

func (r *rig) helper(cg string, args ...string) {
	r.in(cg, 0, []string{helperEnv + "=1"}, append([]string{os.Args[0]}, args...)...)
}

func (r *rig) watch(cg string) string {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	id, err := r.c.Watch(ctx, cg)
	if err != nil {
		r.t.Fatal(err)
	}
	return id
}

func (r *rig) unwatch(id string) *fstrack.Report {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rep, err := r.c.Unwatch(ctx, id)
	if err != nil {
		r.t.Fatal(err)
	}
	if rep.Incomplete {
		r.t.Errorf("report incomplete: lost %d overflow %v", rep.Lost, rep.Overflow)
	}
	return rep
}

// rel returns the report's created and modified paths relative to the
// work folder.
func (r *rig) rel(rep *fstrack.Report) ([]string, []string) {
	created := make([]string, 0, len(rep.Created))
	modified := make([]string, 0, len(rep.Modified))
	for _, c := range rep.Created {
		created = append(created, strings.TrimPrefix(c.Path, r.work+"/"))
	}
	for _, m := range rep.Modified {
		modified = append(modified, strings.TrimPrefix(m.Path, r.work+"/"))
	}
	return created, modified
}

func (r *rig) pre(paths ...string) {
	r.t.Helper()
	for _, p := range paths {
		full := filepath.Join(r.work, p)
		var err error
		if strings.HasSuffix(p, "/") {
			err = os.MkdirAll(full, 0o777)
		} else {
			err = os.WriteFile(full, []byte("before\n"), 0o600)
		}
		if err != nil {
			r.t.Fatal(err)
		}
	}
}

// modes are the two ways the service hooks the kernel.
func modes() []string { return []string{fstrack.ModeLSM, fstrack.ModeFentry} }

const mkdirComm = "mkdir"

func TestIntegrationCases(t *testing.T) {
	t.Parallel()
	for _, mode := range modes() {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			base := newRig(t, mode)
			cases := []struct {
				name             string
				pre              []string
				run              func(r *rig, cg string)
				created, changed []string
			}{
				{name: "new tree and file", run: func(r *rig, cg string) {
					r.sh(cg, "mkdir -p a/b/c && echo x > a/b/c/f && echo y > top")
				}, created: []string{"a", "top"}},
				{name: "open of an existing file", pre: []string{"existing"}, run: func(r *rig, cg string) {
					r.sh(cg, "echo z >> existing && : > existing")
				}},
				{name: "rename over an existing file", pre: []string{"old"}, run: func(r *rig, cg string) {
					r.sh(cg, "echo n > tmp1 && mv -f tmp1 old")
				}, changed: []string{"old"}},
				{name: "renamed new tree", run: func(r *rig, cg string) {
					r.sh(cg, "mkdir x && touch x/f && mkdir x/d && touch x/d/g && mv x y")
				}, created: []string{"y"}},
				{name: "create then delete", run: func(r *rig, cg string) {
					r.sh(cg, "touch t && rm t && mkdir -p d/e && touch d/e/f && rm -r d")
				}},
				{name: "links and special files", run: func(r *rig, cg string) {
					r.sh(cg, "ln -s target sym && touch tgt && ln tgt hard && mkfifo fifo")
					r.helper(cg, "socket", filepath.Join(r.work, "sock"))
					r.helper(cg, "tmpfile", r.work, "tmpf")
				}, created: []string{"fifo", "hard", "sock", "sym", "tgt", "tmpf"}},
				{name: "failed operations", pre: []string{"edir/", "src0", "taken"}, run: func(r *rig, cg string) {
					r.sh(cg, "mkdir edir 2>/dev/null; ln src0 taken 2>/dev/null; true")
				}},
				{name: "exchange", pre: []string{"xa", "xb"}, run: func(r *rig, cg string) {
					r.helper(cg, "exchange", filepath.Join(r.work, "xa"), filepath.Join(r.work, "xb"))
				}, changed: []string{"xa", "xb"}},
				{name: "child cgroup", run: func(r *rig, cg string) {
					child := r.scope(strings.TrimPrefix(cg, r.base+"/") + "/child")
					r.sh(child, "mkdir from-child")
				}, created: []string{"from-child"}},
			}
			for i, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					t.Parallel()
					r := &rig{t: t, c: base.c, base: base.base, work: t.TempDir()}
					r.pre(c.pre...)
					cg := r.scope("case" + strconv.Itoa(i))
					id := r.watch(cg)
					c.run(r, cg)
					created, changed := r.rel(r.unwatch(id))
					if !slices.Equal(created, c.created) {
						t.Errorf("created = %q, want %q", created, c.created)
					}
					if !slices.Equal(changed, c.changed) {
						t.Errorf("modified = %q, want %q", changed, c.changed)
					}
				})
			}
		})
	}
}

func TestIntegrationForksAndThreads(t *testing.T) {
	t.Parallel()
	for _, mode := range modes() {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode)
			r.pre("forks/", "threads/")
			cg := r.scope("many")
			id := r.watch(cg)
			r.sh(cg, "cd forks && for i in $(seq 300); do (: > f$i) & done; wait")
			r.helper(cg, "threads", filepath.Join(r.work, "threads"), "16", "50")
			rep := r.unwatch(id)
			var forks, threads int
			for _, c := range rep.Created {
				switch {
				case strings.HasPrefix(c.Path, r.work+"/forks/"):
					forks++
				case strings.HasPrefix(c.Path, r.work+"/threads/"):
					threads++
				}
			}
			if forks != 300 || threads != 800 {
				t.Errorf("forks %d threads %d, want 300 and 800", forks, threads)
			}
		})
	}
}

// TestIntegrationNegativeControl: files another process makes in the same
// folder while the command runs are not the command's.
func TestIntegrationNegativeControl(t *testing.T) {
	t.Parallel()
	for _, mode := range modes() {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode)
			cg := r.scope("neg")
			id := r.watch(cg)
			done := make(chan struct{})
			outside := make(chan int)
			go func() {
				n := 0
				for {
					select {
					case <-done:
						outside <- n
						return
					case <-time.After(5 * time.Millisecond):
					}
					n++
					_ = os.Mkdir(filepath.Join(r.work, "outside-"+strconv.Itoa(n)), 0o755)
					_ = os.WriteFile(filepath.Join(r.work, "outside-f"+strconv.Itoa(n)), nil, 0o600)
					_ = os.Rename(filepath.Join(r.work, "outside-f"+strconv.Itoa(n)),
						filepath.Join(r.work, "outside-g"+strconv.Itoa(n)))
				}
			}()
			r.sh(cg, "for i in $(seq 20); do touch mine$i; sleep 0.02; done")
			close(done)
			if n := <-outside; n < 10 {
				t.Fatalf("the outside writer made only %d files", n)
			}
			created, changed := r.rel(r.unwatch(id))
			for _, p := range append(created, changed...) {
				if strings.HasPrefix(p, "outside") {
					t.Errorf("recorded %s, which another process made", p)
				}
			}
			if len(created) != 20 {
				t.Errorf("created %d of the command's 20 files", len(created))
			}
		})
	}
}

// TestIntegrationRootInTheUsersScope: a root process in the user's command
// scope, as a sudo child is, is recorded with uid 0.
func TestIntegrationRootInTheUsersScope(t *testing.T) {
	t.Parallel()
	for _, mode := range modes() {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode)
			uid, err := strconv.Atoi(os.Getenv("SUDO_UID"))
			if err != nil || uid == 0 {
				t.Skip("run under sudo, so SUDO_UID names the user")
			}
			// t.TempDir's parent is root's and private.
			if err := os.Chmod(filepath.Dir(r.work), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chown(r.work, uid, uid); err != nil {
				t.Fatal(err)
			}
			cg := r.scope("sudo")
			id := r.watch(cg)
			r.in(cg, uid, nil, "/bin/sh", "-c", "mkdir mine")
			r.sh(cg, "mkdir root-dir && touch mine/root-file && mv -f mine/root-file mine/r2")
			rep := r.unwatch(id)
			got := map[string]fstrack.Top{}
			for _, c := range rep.Created {
				got[strings.TrimPrefix(c.Path, r.work+"/")] = c
			}
			mine, root := got["mine"], got["root-dir"]
			if mine.UID != uint32(uid) || !slices.Equal(mine.UIDs, []uint32{0, uint32(uid)}) { //nolint:gosec // test uid
				t.Errorf("mine = %+v, want uid %d and uids [0 %d]", mine, uid, uid)
			}
			if root.UID != 0 || root.Comm != mkdirComm {
				t.Errorf("root-dir = %+v, want uid 0 by mkdir", root)
			}
		})
	}
}

// A cgroup made while a watch runs is collected from its first process on,
// and dropped again when nothing proves it belongs to the command: a
// decoy that is no systemd-run unit or container is never attributed.
func TestIntegrationNewCgroupWithoutProofIsNotAttributed(t *testing.T) {
	t.Parallel()
	for _, mode := range modes() {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode)
			watched := r.scope("watched.scope")
			id := r.watch(watched)
			decoy := r.base + "/app-decoy.scope"
			if err := os.Mkdir(cgroupRoot+decoy, 0o755); err != nil {
				t.Fatal(err)
			}
			r.helper(decoy, "tmpfile", r.work, "decoy-file")
			time.Sleep(200 * time.Millisecond)
			rep := r.unwatch(id)
			if len(rep.Created) != 0 {
				t.Errorf("created = %+v, want none from the decoy cgroup", rep.Created)
			}
		})
	}
}
