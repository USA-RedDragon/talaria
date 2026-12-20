//go:build linux

package fstrack_test

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/fstrack"
)

const (
	appSlice = "/user.slice/user-1000.slice/user@1000.service/app.slice/"
	dockerID = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

// adoptRig runs a server whose watched commands' processes, pipes and docker
// containers are stubs.
const (
	testVersion = "v-test"
	commDocker  = "docker"
	imgName     = "img"
	runCmd      = "run"
)

type adoptRig struct {
	*harness
	root   string
	mu     sync.Mutex
	procs  map[string][]fstrack.Proc
	linked map[[2]int]bool
	docker map[string]fstrack.DockerInfo
	// notReady holds every link back: a unit process has no stdio yet.
	notReady atomic.Bool
}

func newAdoptRig(t *testing.T) *adoptRig {
	t.Helper()
	root := t.TempDir()
	r := &adoptRig{root: root, procs: map[string][]fstrack.Proc{}, linked: map[[2]int]bool{},
		docker: map[string]fstrack.DockerInfo{}}
	src := newFake()
	srv := fstrack.NewServer(src, fstrack.ServerOptions{CgroupRoot: root, Version: testVersion, SkipFSCheck: true,
		DrainTimeout: 2 * time.Second,
		Procs: func(cg string) []fstrack.Proc {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.procs[cg]
		},
		Linked: func(a, b int) bool { return !r.notReady.Load() && r.linked[[2]int{a, b}] },
		Docker: func(id string) (fstrack.DockerInfo, error) {
			if i, ok := r.docker[id]; ok {
				return i, nil
			}
			return fstrack.DockerInfo{}, errors.New("no such container")
		}})
	ctx, cancel := context.WithCancel(context.Background())
	go srv.Run(ctx)
	t.Cleanup(func() {
		cancel()
		_ = src.Close()
	})
	r.harness = &harness{t: t, src: src, srv: srv}
	return r
}

// command starts a watched command of uid 1000 in scope name with the given
// processes, and returns its cgroup and watch id.
func (r *adoptRig) command(c *fstrack.Client, name string, procs ...fstrack.Proc) (string, string) {
	r.t.Helper()
	cg := appSlice + name + ".scope"
	if err := os.MkdirAll(filepath.Join(r.root, cg), 0o755); err != nil {
		r.t.Fatal(err)
	}
	r.setProcs(cg, procs)
	w, err := c.Watch(ctx(r.t), cg)
	if err != nil {
		r.t.Fatal(err)
	}
	return cg, w
}

func (r *adoptRig) setProcs(cg string, procs []fstrack.Proc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.procs[cg] = procs
}

// made reports a new cgroup the way the programs do: they put it in the
// watch map, then send the event.
func (r *adoptRig) made(id uint64, p string) {
	_ = r.src.Watch(id)
	r.src.emit(fstrack.Event{Kind: fstrack.KindCgMkdir, Cgroup: id, Path: p})
}

func (r *adoptRig) creates(id uint64, pid uint32, p string) {
	r.src.emit(fstrack.Event{Kind: fstrack.KindAttempt, Op: fstrack.OpOpenCreate, TID: pid, PID: pid, UID: 1000, Cgroup: id, Path: p})
}

func created(t *testing.T, c *fstrack.Client, w string) []string {
	t.Helper()
	rep, err := c.Unwatch(ctx(t), w)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(rep.Created))
	for _, c := range rep.Created {
		out = append(out, c.Path)
	}
	return out
}

func sysRun(pid int, args ...string) fstrack.Proc {
	return fstrack.Proc{PID: pid, Comm: "systemd-run", Argv: append([]string{"systemd-run", "--user"}, args...)}
}

func TestNamedUnitOfTheCommandIsAttributed(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, w := r.command(c, "a", sysRun(10, "--wait", "--unit=wx-check", "env", "CARGO_TARGET_DIR=/h/spare/wx-target", "cargo", "test"))
	r.made(500, appSlice+"wx-check.service")
	r.creates(500, 501, "/h/spare/wx-target")
	if got := created(t, c, w); !slices.Equal(got, []string{"/h/spare/wx-target"}) {
		t.Errorf("created = %v, want the unit's path", got)
	}
}

func TestAdoptedLossReachesOnlyItsWatch(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	cg, w := r.command(c, "a", sysRun(10, "--unit=build", "make"), sysRun(11, "--unit=test", "make"))
	_, other := r.command(c, "b")
	id := inode(t, filepath.Join(r.root, cg))
	r.src.mu.Lock()
	r.src.lost[id] = 1
	r.src.lost[500], r.src.lost[501], r.src.lost[502] = 2, 4, 8
	r.src.mu.Unlock()
	r.made(500, appSlice+"build.service")
	r.made(501, appSlice+"test.service")
	r.made(502, appSlice+"unrelated.scope")
	r.creates(500, 510, "/h/artifact")
	r.src.emit(fstrack.Event{Kind: fstrack.KindCgRmdir, Cgroup: 500})
	rep, err := c.Unwatch(ctx(t), w)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Lost != 7 || !rep.Incomplete || len(rep.Created) != 1 {
		t.Errorf("active and exited units: got %+v, want 7 lost and the surviving path", rep)
	}
	rep, err = c.Unwatch(ctx(t), other)
	if err != nil || rep.Lost != 0 || rep.Incomplete {
		t.Errorf("other watch: %+v, %v", rep, err)
	}
}

func TestPendingChangesOverflowFollowsProvenScope(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, w := r.command(c, "a", sysRun(10, "--scope", "make"))
	r.made(500, appSlice+"run-u1.scope")
	for range 8193 { // one beyond maxPending before PID 10 proves ownership
		r.creates(500, 11, "/h/before")
	}
	r.creates(500, 10, "/h/after")
	r.src.emit(fstrack.Event{Kind: fstrack.KindCgRmdir, Cgroup: 500})
	rep, err := c.Unwatch(ctx(t), w)
	if err != nil || !rep.Incomplete || !rep.Overflow || rep.Lost != 0 || len(rep.Created) != 2 {
		t.Errorf("want overflow after proof, got %+v, %v", rep, err)
	}
}

func TestDelayedMkdirDoesNotAdoptThePrimaryWatch(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	cg, w := r.command(c, "a")
	id := inode(t, filepath.Join(r.root, cg))
	r.src.emit(fstrack.Event{Kind: fstrack.KindCgMkdir, Cgroup: id, Path: cg})
	rep, err := c.Unwatch(ctx(t), w)
	if err != nil || len(rep.Units) != 0 {
		t.Errorf("primary cgroup was adopted: %+v, %v", rep, err)
	}
}

func TestOnlyAdoptedEventsLostStillMarksReportIncomplete(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, w := r.command(c, "a", sysRun(10, "--unit=build", "make"))
	r.src.mu.Lock()
	r.src.lost[500] = 3
	r.src.mu.Unlock()
	r.made(500, appSlice+"build.service")
	rep, err := c.Unwatch(ctx(t), w)
	if err != nil || !rep.Incomplete || rep.Lost != 3 {
		t.Errorf("want incomplete and 3 lost, got %+v, %v", rep, err)
	}
}

func TestPipedRunUnitInAFlockScriptIsAttributed(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, w := r.command(c, "a",
		fstrack.Proc{PID: 8, Comm: "flock", Argv: []string{"flock", "/l", "sh", "x.sh"}},
		fstrack.Proc{PID: 9, Comm: "sh", Argv: []string{"sh", "x.sh"}},
		sysRun(10, "--wait", "--pipe", "cargo", "test"))
	r.linked[[2]int{10, 601}] = true
	r.made(600, appSlice+"run-r123.service")
	r.creates(600, 601, "/h/spare/target-a")
	if got := created(t, c, w); !slices.Equal(got, []string{"/h/spare/target-a"}) {
		t.Errorf("created = %v, want the unit's path", got)
	}
}

func TestDockerContainerNamingTheCommandsBindMountIsAttributed(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, w := r.command(c, "a", fstrack.Proc{PID: 20, Comm: commDocker, Argv: []string{commDocker, runCmd, "--rm", "-v", "/h/spare/data:/data", imgName, "touch", "/data/f"}})
	r.docker[dockerID] = fstrack.DockerInfo{Name: "/zealous", Sources: []string{"/h/spare/data"}}
	r.made(700, "/system.slice/docker-"+dockerID+".scope")
	r.creates(700, 701, "/h/spare/data/f")
	if got := created(t, c, w); !slices.Equal(got, []string{"/h/spare/data/f"}) {
		t.Errorf("created = %v, want the container's file", got)
	}
}

func TestDockerContainerNamedByTheCommandIsAttributed(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, w := r.command(c, "a", fstrack.Proc{PID: 20, Comm: commDocker, Argv: []string{commDocker, runCmd, "--name=job1", imgName}})
	r.docker[dockerID] = fstrack.DockerInfo{Name: "/job1"}
	r.made(700, "/system.slice/docker-"+dockerID+".scope")
	r.creates(700, 701, "/h/spare/out")
	if got := created(t, c, w); !slices.Equal(got, []string{"/h/spare/out"}) {
		t.Errorf("created = %v", got)
	}
}

func TestUnprovenDockerContainerIsNotAttributedAndSaysSo(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, w := r.command(c, "a", fstrack.Proc{PID: 20, Comm: commDocker, Argv: []string{commDocker, runCmd, imgName}})
	r.docker[dockerID] = fstrack.DockerInfo{Name: "/other", Sources: []string{"/h/elsewhere"}}
	r.made(700, "/system.slice/docker-"+dockerID+".scope")
	r.creates(700, 701, "/h/spare/out")
	rep, err := c.Unwatch(ctx(t), w)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Created) != 0 {
		t.Errorf("created = %+v, want none", rep.Created)
	}
	if len(rep.Notes) != 1 || !strings.Contains(rep.Notes[0], "not tied") {
		t.Errorf("notes = %v, want one saying the container is not tied", rep.Notes)
	}
	if r.src.isWatched(700) {
		t.Error("the unproven container's cgroup is still in the watch map")
	}
}

// Nothing is attributed without a proven link: a desktop app, an unlinked
// run unit, another command's named unit and a stranger's container, all
// created while a watch runs.
func TestUnlinkedCgroupsDuringAWatchAreNotAttributed(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, wa := r.command(c, "a", sysRun(10, "--wait", "--pipe", "--unit=mine", "true"))
	_, wb := r.command(c, "b", sysRun(11, "--wait", "--unit=theirs", "true"))
	r.made(800, appSlice+"app-firefox-1234.scope")
	r.made(801, appSlice+"app-org.kde.dolphin@1.service")
	r.made(802, appSlice+"run-runrelated.service") // no process shares a pipe with a systemd-run
	r.made(803, appSlice+"theirs.service")
	r.made(804, "/system.slice/docker-"+dockerID+".scope")
	r.made(805, appSlice+"mine2.service")
	for i, id := range []uint64{800, 801, 802, 803, 804, 805} {
		r.creates(id, uint32(900+i), "/home/u/f"+string(rune('a'+i)))
	}
	got := created(t, c, wa)
	if len(got) != 0 {
		t.Errorf("A got %v, want none", got)
	}
	// B's named unit is its own and only its own.
	if gotB := created(t, c, wb); !slices.Equal(gotB, []string{"/home/u/fd"}) {
		t.Errorf("B got %v, want only its named unit's file", gotB)
	}
	for _, id := range []uint64{800, 801, 802, 804, 805} {
		if r.src.isWatched(id) && id != 802 {
			t.Errorf("cgroup %d is still in the watch map", id)
		}
	}
}

func TestAmbiguousPipeLinkIsNotAttributed(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, wa := r.command(c, "a", sysRun(10, "--pipe", "true"))
	_, wb := r.command(c, "b", sysRun(11, "--pipe", "true"))
	r.linked[[2]int{10, 601}] = true
	r.linked[[2]int{11, 601}] = true // both appear to hold the process's pipe
	r.made(600, appSlice+"run-r9.service")
	r.creates(600, 601, "/h/f")
	if got := created(t, c, wa); len(got) != 0 {
		t.Errorf("A got %v", got)
	}
	if got := created(t, c, wb); len(got) != 0 {
		t.Errorf("B got %v", got)
	}
}

func TestRemovedCgroupIsForgotten(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, w := r.command(c, "a", sysRun(10, "--unit=u", "true"))
	r.made(500, appSlice+"u.service")
	r.src.emit(fstrack.Event{Kind: fstrack.KindCgRmdir, Cgroup: 500})
	r.creates(500, 501, "/h/late")
	if got := created(t, c, w); len(got) != 0 {
		t.Errorf("created = %v after the cgroup was removed", got)
	}
}

var _ = net.Pipe

// The unit's process can be gone before its events are read: its link to
// the systemd-run is proven when the cgroup appears.
func TestRunUnitThatEndedBeforeItsEventsAreReadIsAttributed(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, w := r.command(c, "a", sysRun(10, "--wait", "--pipe", "true"))
	unit := appSlice + "run-r5.service"
	r.procs[unit] = []fstrack.Proc{{PID: 777, Comm: "sh"}}
	r.linked[[2]int{10, 777}] = true
	r.made(610, unit)
	time.Sleep(100 * time.Millisecond)
	r.creates(610, 999, "/h/spare/fast")
	if got := created(t, c, w); !slices.Equal(got, []string{"/h/spare/fast"}) {
		t.Errorf("created = %v", got)
	}
}

// The first process of a unit is the manager's helper until it sets up its
// stdio and execs: its descriptors are unreadable or not yet the pipe, so
// the proof has to look again.
func TestRunUnitWhoseFirstProcessHasNoStdioYetIsAttributed(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, w := r.command(c, "a", sysRun(10, "--wait", "--pipe", "true"))
	unit := appSlice + "run-r6.service"
	r.procs[unit] = []fstrack.Proc{{PID: 777, Comm: "sh"}}
	r.linked[[2]int{10, 777}] = true
	r.notReady.Store(true)
	r.made(611, unit)
	time.Sleep(30 * time.Millisecond)
	r.notReady.Store(false)
	time.Sleep(100 * time.Millisecond)
	r.creates(611, 999, "/h/spare/slow")
	if got := created(t, c, w); !slices.Equal(got, []string{"/h/spare/slow"}) {
		t.Errorf("created = %v", got)
	}
}

func adopted(t *testing.T, c *fstrack.Client, w string) []fstrack.Unit {
	t.Helper()
	got, err := c.Adopted(ctx(t), w)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// A unit that systemd-run --user hands to the user manager outlives the
// systemd-run: the watch lists it, and the files it writes after the
// systemd-run is gone still belong to the command while the watch runs.
func TestNamedUnitIsListedAndKeepsItsFilesAfterTheSystemdRunEnded(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	cg, w := r.command(c, "a", sysRun(10, "--unit", "sdk-osxcross", "docker", "buildx", "build", "-o", "type=local,dest=/h/spare/out", "."))
	unit := appSlice + "sdk-osxcross.service"
	r.made(500, unit)
	if got := adopted(t, c, w); !slices.Equal(got, []fstrack.Unit{{Cgroup: unit, ID: 500}}) {
		t.Fatalf("adopted = %+v, want the named unit", got)
	}
	r.setProcs(cg, nil) // systemd-run returned; the unit runs on
	r.creates(500, 501, "/h/spare/out")
	rep, err := c.Unwatch(ctx(t), w)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Created) != 1 || rep.Created[0].Path != "/h/spare/out" {
		t.Errorf("created = %+v, want the unit's output", rep.Created)
	}
	if !slices.Equal(rep.Units, []fstrack.Unit{{Cgroup: unit, ID: 500}}) {
		t.Errorf("report units = %+v, want the named unit", rep.Units)
	}
}

func TestNamedScopeUnitIsAttributed(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, w := r.command(c, "a", sysRun(10, "--scope", "--unit=job1", "make"))
	r.made(510, appSlice+"job1.scope")
	r.creates(510, 10, "/h/spare/build")
	if got := adopted(t, c, w); !slices.Equal(got, []fstrack.Unit{{Cgroup: appSlice + "job1.scope", ID: 510}}) {
		t.Errorf("adopted = %+v", got)
	}
	if got := created(t, c, w); !slices.Equal(got, []string{"/h/spare/build"}) {
		t.Errorf("created = %v", got)
	}
}

// systemd-run --scope moves its own process into the new scope and execs
// the command there: the scope is proven by that same process.
func TestUnnamedRunScopeIsProvenByTheSystemdRunProcessMovingIntoIt(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, wa := r.command(c, "a", sysRun(10, "--scope", "make"))
	_, wb := r.command(c, "b", sysRun(11, "--scope", "make"))
	unit := appSlice + "run-u77.scope"
	r.setProcs(unit, []fstrack.Proc{{PID: 10, Comm: "make"}})
	r.made(520, unit)
	time.Sleep(50 * time.Millisecond)
	r.creates(520, 10, "/h/spare/scoped")
	if got := adopted(t, c, wa); !slices.Equal(got, []fstrack.Unit{{Cgroup: unit, ID: 520}}) {
		t.Errorf("A adopted = %+v, want the scope", got)
	}
	if got := adopted(t, c, wb); len(got) != 0 {
		t.Errorf("B adopted = %+v, want none", got)
	}
	if got := created(t, c, wa); !slices.Equal(got, []string{"/h/spare/scoped"}) {
		t.Errorf("A created = %v", got)
	}
	if got := created(t, c, wb); len(got) != 0 {
		t.Errorf("B created = %v", got)
	}
}

// A scope whose process is no watched systemd-run is no command's: a
// desktop app or a unit started outside any talaria command.
func TestScopeOfAnUnwatchedProcessIsNotAdopted(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, w := r.command(c, "a", sysRun(10, "--scope", "make"))
	unit := appSlice + "run-u78.scope"
	r.setProcs(unit, []fstrack.Proc{{PID: 99, Comm: "make"}})
	r.made(530, unit)
	time.Sleep(50 * time.Millisecond)
	r.creates(530, 99, "/h/spare/foreign")
	if got := adopted(t, c, w); len(got) != 0 {
		t.Errorf("adopted = %+v, want none", got)
	}
	if got := created(t, c, w); len(got) != 0 {
		t.Errorf("created = %v, want none", got)
	}
}

func TestAdoptedOfAnotherUsersWatchIsRefused(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t)
	c := r.client(1000)
	_, w := r.command(c, "a", sysRun(10, "--unit=u", "true"))
	other := r.client(1001)
	if _, err := other.Adopted(ctx(t), w); !errors.Is(err, fstrack.ErrNoWatch) {
		t.Errorf("err = %v, want ErrNoWatch", err)
	}
}
