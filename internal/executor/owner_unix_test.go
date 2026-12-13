//go:build unix

package executor_test

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/executor"
)

// fakeProc writes /proc/<pid>/cgroup under root.
func fakeProc(t *testing.T, root string, pid int, cgroup string) {
	t.Helper()
	dir := filepath.Join(root, strconv.Itoa(pid))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup"), []byte(cgroup), 0o600); err != nil {
		t.Fatal(err)
	}
}

const testChat = "chat-1"

const unitA = "talaria-cmd-0123456789abcdef.scope"

func scopeCgroup(unit string) string {
	return "0::/user.slice/user-1000.slice/user@1000.service/app.slice/" + unit + "\n"
}

func TestOwnersReportsTheScopeAndItsRecordedOwner(t *testing.T) {
	t.Parallel()
	spool := t.TempDir()
	sp := newSpool(t, filepath.Join(spool, "commands"), nil)
	proc := t.TempDir()
	sp.ProcRoot = proc
	fakeProc(t, proc, 4242, scopeCgroup(unitA))
	fakeProc(t, proc, 4243, "0::/user.slice/user-1000.slice/session-2.scope\n")
	if err := sp.RecordOwner(unitA, executor.Owner{Chat: testChat, By: "sa-0-x", Session: "sess-1"}); err != nil {
		t.Fatal(err)
	}
	got := sp.Owners([]int{4242, 4243, 4244})
	want := map[int]executor.PidOwner{
		4242: {Unit: unitA, Owner: executor.Owner{Chat: testChat, By: "sa-0-x", Session: "sess-1"}},
		4243: {},
		4244: {},
	}
	for pid, w := range want {
		if got[pid] != w {
			t.Errorf("pid %d: got %+v, want %+v", pid, got[pid], w)
		}
	}
}

// The record lives with the scope, not with the command's spool directory: a command that ended and left a
// background process behind still has its owner, and a new Spool (a restarted daemon) reads it.
func TestOwnersSurviveTheSpoolDirectoryAndADaemonRestart(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	dir := filepath.Join(base, "commands")
	sp := newSpool(t, dir, nil)
	if err := sp.RecordOwner(unitA, executor.Owner{Chat: testChat, By: testChat}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	proc := t.TempDir()
	fakeProc(t, proc, 77, scopeCgroup(unitA))
	again := newSpool(t, dir, nil)
	again.ProcRoot = proc
	if got := again.Owners([]int{77})[77]; got.Unit != unitA || got.Chat != testChat {
		t.Fatalf("got %+v", got)
	}
}

// A scope started before owners were recorded has none: reported as a scope without an owner, never guessed.
func TestOwnersOfAScopeWithoutARecordHaveNoOwner(t *testing.T) {
	t.Parallel()
	sp := newSpool(t, filepath.Join(t.TempDir(), "commands"), nil)
	proc := t.TempDir()
	sp.ProcRoot = proc
	fakeProc(t, proc, 9, scopeCgroup("talaria-cmd-ffffffffffffffff.scope"))
	got := sp.Owners([]int{9})[9]
	if got.Unit != "talaria-cmd-ffffffffffffffff.scope" || got.Owner != (executor.Owner{}) {
		t.Fatalf("got %+v", got)
	}
}

func TestOwnersIgnoreLookalikeUnits(t *testing.T) {
	t.Parallel()
	sp := newSpool(t, filepath.Join(t.TempDir(), "commands"), nil)
	proc := t.TempDir()
	sp.ProcRoot = proc
	fakeProc(t, proc, 5, "0::/user.slice/talaria-cmd-../evil.scope\n")
	fakeProc(t, proc, 6, "0::/user.slice/talaria-cmd-xyz.scope\n")
	if got := sp.Owners([]int{5, 6}); got[5].Unit != "" || got[6].Unit != "" {
		t.Fatalf("got %+v", got)
	}
}

func ownerFile(t *testing.T, sp *executor.Spool, unit string) string {
	t.Helper()
	p := filepath.Join(filepath.Dir(sp.Dir), "owners", unit+".json")
	if _, err := os.Stat(p); err != nil {
		return ""
	}
	return p
}

func TestForgetOwnersRemovesRecordsOfScopesThatAreGone(t *testing.T) {
	t.Parallel()
	sp := newSpool(t, filepath.Join(t.TempDir(), "commands"), nil)
	if err := sp.RecordOwner(unitA, executor.Owner{Chat: "c"}); err != nil {
		t.Fatal(err)
	}
	young := func(string) bool { return false }
	sp.ForgetOwners(young)
	if got := ownerFile(t, sp, unitA); got == "" {
		t.Fatal("a record younger than a minute must stay: its scope may not exist yet")
	}
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(ownerFile(t, sp, unitA), old, old); err != nil {
		t.Fatal(err)
	}
	sp.ForgetOwners(func(string) bool { return true })
	if got := ownerFile(t, sp, unitA); got == "" {
		t.Fatal("a record of a live scope must stay")
	}
	sp.ForgetOwners(young)
	proc := t.TempDir()
	sp.ProcRoot = proc
	fakeProc(t, proc, 3, scopeCgroup(unitA))
	if got := sp.Owners([]int{3})[3]; got.Chat != "" {
		t.Fatalf("record should be gone, got %+v", got)
	}
}
