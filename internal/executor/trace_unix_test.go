//go:build unix

package executor_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/executor"
	"github.com/USA-RedDragon/talaria/internal/fstrack"
)

// watchID is the id of the fake tracer's watches.
const (
	watchID  = "w-1"
	exitZero = "exit 0"
)

// fakeTracer records the watches the spool asks for.
type fakeTracer struct {
	mu       sync.Mutex
	cgroups  []string
	finished []string
	// onWatch runs inside Watch, before it returns.
	onWatch  func()
	watchErr error
	// extra are more created paths the report holds.
	extra []string
}

func (f *fakeTracer) Watch(_ context.Context, cgroup string) (string, error) {
	if f.onWatch != nil {
		f.onWatch()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.watchErr != nil {
		return "", f.watchErr
	}
	f.cgroups = append(f.cgroups, cgroup)
	return watchID, nil
}

func (f *fakeTracer) Finish(_ context.Context, id string) (*fstrack.Report, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.finished = append(f.finished, id)
	created := make([]fstrack.Top, 0, 1+len(f.extra))
	created = append(created, fstrack.Top{Path: "/w/x", UID: 1000})
	for _, e := range f.extra {
		created = append(created, fstrack.Top{Path: e})
	}
	return &fstrack.Report{Mode: "lsm", Result: fstrack.Result{Created: created}}, nil
}

// tracedSpool is a spool whose commands run in a scope (a fake
// systemd-run that runs them in place) and are traced by tr.
func tracedSpool(t *testing.T, dir string, tr executor.Tracer) *executor.Spool {
	t.Helper()
	bin, _ := fakeSystemd(t, "", "")
	sp := newSpool(t, dir, scopeIn(bin))
	sp.Tracer = tr
	return sp
}

func ownCgroup(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		t.Skip("no /proc/self/cgroup")
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if cg, ok := strings.CutPrefix(line, "0::"); ok {
			return cg
		}
	}
	t.Skip("no cgroup v2")
	return ""
}

// TestSpoolWatchesTheCgroupBeforeTheCommandRuns: the holder waits in its
// cgroup until the tracer has registered it, so nothing the command does
// happens before the watch.
func TestSpoolWatchesTheCgroupBeforeTheCommandRuns(t *testing.T) {
	t.Parallel()
	want := ownCgroup(t)
	work := t.TempDir()
	marker := filepath.Join(work, "marker")
	tr := &fakeTracer{}
	var early bool
	tr.onWatch = func() {
		time.Sleep(200 * time.Millisecond)
		_, err := os.Stat(marker)
		early = err == nil
	}
	sp := tracedSpool(t, t.TempDir(), tr)
	p, err := sp.Start("1", "bash", executor.Request{Cmd: "touch marker", Cwd: work}, func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	res := waitResult(t, p)
	if early {
		t.Error("the command ran before the watch was registered")
	}
	if len(tr.cgroups) != 1 || tr.cgroups[0] != want {
		t.Errorf("watched %q, want [%q]", tr.cgroups, want)
	}
	if res.Trace == nil || len(res.Trace.Created) != 1 || len(tr.finished) != 1 || tr.finished[0] != watchID {
		t.Errorf("trace %+v, finished %q", res.Trace, tr.finished)
	}
}

func TestSpoolWithoutAScopeIsNotTraced(t *testing.T) {
	t.Parallel()
	tr := &fakeTracer{}
	sp := newSpool(t, t.TempDir(), nil)
	sp.Tracer = tr
	p, err := sp.Start("1", "bash", executor.Request{Cmd: exitZero, Cwd: t.TempDir()}, func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	if res := waitResult(t, p); res.Trace != nil || len(tr.cgroups) != 0 {
		t.Errorf("trace %+v watched %q", res.Trace, tr.cgroups)
	}
}

func TestSpoolRunsUntracedWhenTheWatchFails(t *testing.T) {
	t.Parallel()
	ownCgroup(t)
	tr := &fakeTracer{watchErr: errors.New("no service")}
	sp := tracedSpool(t, t.TempDir(), tr)
	var out collector
	p, err := sp.Start("1", "bash", executor.Request{Cmd: "echo ran", Cwd: t.TempDir()}, out.write)
	if err != nil {
		t.Fatal(err)
	}
	res := waitResult(t, p)
	if res.Code != 0 || out.String() != "ran\n" || res.Trace != nil || len(tr.finished) != 0 {
		t.Errorf("result %+v output %q finished %q", res, out.String(), tr.finished)
	}
}

// TestSpoolFinishesTheWatchOfAnAdoptedCommand: after a daemon restart the
// next daemon ends the watch the first one started.
func TestSpoolFinishesTheWatchOfAnAdoptedCommand(t *testing.T) {
	t.Parallel()
	ownCgroup(t)
	spoolDir, work := t.TempDir(), t.TempDir()
	tr := &fakeTracer{}
	sp1 := tracedSpool(t, spoolDir, tr)
	var out collector
	p1, err := sp1.Start("cmd-1", "bash", executor.Request{Cwd: work, Timeout: time.Minute,
		Cmd: "echo first; while [ ! -e gate ]; do sleep 0.02; done"}, out.write)
	if err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the first line", func() bool { return out.String() == "first\n" })
	p1.Release()
	sp2 := tracedSpool(t, spoolDir, tr)
	p2 := sp2.Adopt(adoptOne(t, sp2, "cmd-1"), func([]byte) {})
	if err := os.WriteFile(filepath.Join(work, "gate"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res := waitResult(t, p2)
	if res.Trace == nil || len(tr.finished) != 1 || tr.finished[0] != watchID {
		t.Errorf("trace %+v finished %q", res.Trace, tr.finished)
	}
}

// TestSpoolLeavesItsOwnFilesOutOfTheTrace: the holder writes the pid and
// exit files in the command's spool folder from inside the scope; they are
// not the command's.
func TestSpoolLeavesItsOwnFilesOutOfTheTrace(t *testing.T) {
	t.Parallel()
	ownCgroup(t)
	spoolDir := t.TempDir()
	tr := &fakeTracer{extra: []string{filepath.Join(spoolDir, "x", "pid"), filepath.Join(spoolDir, "x"), spoolDir + "-not/f"}}
	sp := tracedSpool(t, spoolDir, tr)
	p, err := sp.Start("1", "bash", executor.Request{Cmd: exitZero, Cwd: t.TempDir()}, func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	res := waitResult(t, p)
	got := make([]string, 0, len(res.Trace.Created))
	for _, c := range res.Trace.Created {
		got = append(got, c.Path)
	}
	if want := []string{"/w/x", spoolDir + "-not/f"}; !slices.Equal(got, want) {
		t.Errorf("created %q, want %q", got, want)
	}
}

// A background job outlives the command that started it, in the command's
// scope. The watch must follow the job, not end with the starting command:
// the exit goes out without a trace, and the report comes when the scope is
// empty.
func TestSpoolKeepsTheWatchWhileTheScopeStillHoldsProcesses(t *testing.T) {
	t.Parallel()
	ownCgroup(t)
	tr := &fakeTracer{}
	sp := tracedSpool(t, t.TempDir(), tr)
	var busy atomic.Bool
	busy.Store(true)
	sp.Busy = func(string, int) bool { return busy.Load() }
	p, err := sp.Start("1", "bash", executor.Request{Cmd: exitZero, Cwd: t.TempDir(), LateTrace: true}, func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	res := waitResult(t, p)
	if res.Trace != nil || res.Late == nil {
		t.Fatalf("trace %+v late %v, want a late report only", res.Trace, res.Late)
	}
	tr.mu.Lock()
	n := len(tr.finished)
	tr.mu.Unlock()
	if n != 0 {
		t.Fatalf("the watch ended while the scope held processes")
	}
	busy.Store(false)
	select {
	case rep := <-res.Late:
		if rep == nil || len(rep.Created) != 1 {
			t.Errorf("late report %+v", rep)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no late report once the scope emptied")
	}
}

func TestSpoolEndsTheWatchAtOnceWithoutLateTraceOrSurvivors(t *testing.T) {
	t.Parallel()
	ownCgroup(t)
	for name, req := range map[string]executor.Request{
		"no capability": {Cmd: exitZero, LateTrace: false},
		"no survivors":  {Cmd: exitZero, LateTrace: true},
	} {
		tr := &fakeTracer{}
		sp := tracedSpool(t, t.TempDir(), tr)
		sp.Busy = func(string, int) bool { return name == "no capability" }
		req.Cwd = t.TempDir()
		p, err := sp.Start("1", "bash", req, func([]byte) {})
		if err != nil {
			t.Fatal(err)
		}
		if res := waitResult(t, p); res.Trace == nil || res.Late != nil {
			t.Errorf("%s: trace %+v late %v, want the trace at once", name, res.Trace, res.Late)
		}
	}
}
