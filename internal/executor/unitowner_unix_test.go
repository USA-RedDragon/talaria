//go:build unix

package executor_test

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/executor"
	"github.com/USA-RedDragon/talaria/internal/fstrack"
)

const unitCg = "/user.slice/user-1000.slice/user@1000.service/app.slice/sdk-osxcross.service"

// unitTracer is a fakeTracer whose watch proved a systemd-run unit.
type unitTracer struct {
	fakeTracer
	umu   sync.Mutex
	units []fstrack.Unit
}

func (u *unitTracer) Adopted(_ context.Context, _ string) ([]fstrack.Unit, error) {
	u.umu.Lock()
	defer u.umu.Unlock()
	return append([]fstrack.Unit(nil), u.units...), nil
}

func cgroupDir(t *testing.T, root, cg string) uint64 {
	t.Helper()
	dir := filepath.Join(root, cg)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatal("no inode")
	}
	return st.Ino
}

// systemd-run --user hands the work to the user manager and returns: the
// command's scope is empty, but the unit it started runs on. The watch
// follows the unit, the unit is recorded as the command owner's, and the
// report comes when the unit has ended.
func TestSpoolFollowsAUnitTheCommandStartedAndRecordsItsOwner(t *testing.T) {
	t.Parallel()
	ownCgroup(t)
	cgRoot := t.TempDir()
	id := cgroupDir(t, cgRoot, unitCg)
	tr := &unitTracer{units: []fstrack.Unit{{Cgroup: unitCg, ID: id}}}
	sp := tracedSpool(t, t.TempDir(), tr)
	sp.CgroupRoot = cgRoot
	proc := t.TempDir()
	sp.ProcRoot = proc
	fakeProc(t, proc, 3208411, "0::"+unitCg+"\n")
	var unitRuns atomic.Bool
	unitRuns.Store(true)
	sp.Busy = func(cg string, _ int) bool { return cg == unitCg && unitRuns.Load() }
	owner := executor.Owner{Chat: testChat, By: "sa-1-w", Session: "sess-w"}
	p, err := sp.Start("1", "bash", executor.Request{Cmd: exitZero, Cwd: t.TempDir(), LateTrace: true, Owner: owner}, func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	res := waitResult(t, p)
	if res.Trace != nil || res.Late == nil {
		t.Fatalf("trace %+v late %v, want a late report while the unit runs", res.Trace, res.Late)
	}
	got := sp.Owners([]int{3208411})[3208411]
	if want := (executor.PidOwner{Unit: "sdk-osxcross.service", Owner: owner}); got != want {
		t.Errorf("owner of the unit's process = %+v, want %+v", got, want)
	}
	tr.mu.Lock()
	n := len(tr.finished)
	tr.mu.Unlock()
	if n != 0 {
		t.Fatal("the watch ended while the unit ran")
	}
	unitRuns.Store(false)
	select {
	case rep := <-res.Late:
		if rep == nil || len(rep.Created) != 1 {
			t.Errorf("late report %+v", rep)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no late report once the unit ended")
	}
}

func recordUnit(t *testing.T, sp *executor.Spool, u fstrack.Unit, o executor.Owner) {
	t.Helper()
	if err := sp.RecordUnitOwner(u, o); err != nil {
		t.Fatal(err)
	}
}

// A unit of the same name started again later is another cgroup: the
// record of the first does not make it the chat's.
func TestOwnersOfAUnitMadeAgainHaveNoOwner(t *testing.T) {
	t.Parallel()
	cgRoot, proc := t.TempDir(), t.TempDir()
	sp := newSpool(t, filepath.Join(t.TempDir(), "commands"), nil)
	sp.CgroupRoot, sp.ProcRoot = cgRoot, proc
	id := cgroupDir(t, cgRoot, unitCg)
	recordUnit(t, sp, fstrack.Unit{Cgroup: unitCg, ID: id + 1}, executor.Owner{Chat: testChat})
	fakeProc(t, proc, 50, "0::"+unitCg+"\n")
	if got := sp.Owners([]int{50})[50]; got != (executor.PidOwner{}) {
		t.Errorf("owner = %+v, want none", got)
	}
}

// A unit no traced command started (one the user ran, a desktop app) has
// no record and no owner; a process in a sub-cgroup of an adopted unit has
// the unit's.
func TestOwnersOfUnitsByTheirCgroup(t *testing.T) {
	t.Parallel()
	cgRoot, proc := t.TempDir(), t.TempDir()
	sp := newSpool(t, filepath.Join(t.TempDir(), "commands"), nil)
	sp.CgroupRoot, sp.ProcRoot = cgRoot, proc
	id := cgroupDir(t, cgRoot, unitCg)
	cgroupDir(t, cgRoot, unitCg+"/payload")
	other := "/user.slice/user-1000.slice/user@1000.service/app.slice/sdk-other.service"
	cgroupDir(t, cgRoot, other)
	owner := executor.Owner{Chat: testChat, By: testChat}
	recordUnit(t, sp, fstrack.Unit{Cgroup: unitCg, ID: id}, owner)
	fakeProc(t, proc, 60, "0::"+unitCg+"/payload\n")
	fakeProc(t, proc, 61, "0::"+other+"\n")
	got := sp.Owners([]int{60, 61})
	if want := (executor.PidOwner{Unit: "sdk-osxcross.service", Owner: owner}); got[60] != want {
		t.Errorf("sub-cgroup process: %+v, want %+v", got[60], want)
	}
	if got[61] != (executor.PidOwner{}) {
		t.Errorf("unadopted unit: %+v, want none", got[61])
	}
}

func TestForgetOwnersRemovesRecordsOfUnitsThatAreGone(t *testing.T) {
	t.Parallel()
	cgRoot := t.TempDir()
	sp := newSpool(t, filepath.Join(t.TempDir(), "commands"), nil)
	sp.CgroupRoot = cgRoot
	id := cgroupDir(t, cgRoot, unitCg)
	recordUnit(t, sp, fstrack.Unit{Cgroup: unitCg, ID: id}, executor.Owner{Chat: "c"})
	sp.ForgetUnitOwners(0)
	if n := len(unitRecords(t, sp)); n != 1 {
		t.Fatalf("%d records, want the live unit's", n)
	}
	if err := os.Remove(filepath.Join(cgRoot, unitCg)); err != nil {
		t.Fatal(err)
	}
	sp.ForgetUnitOwners(0)
	if n := len(unitRecords(t, sp)); n != 0 {
		t.Errorf("%d records, want none once the unit is gone", n)
	}
}

func unitRecords(t *testing.T, sp *executor.Spool) []os.DirEntry {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(filepath.Dir(sp.Dir), "owners", "units"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return ents
}
