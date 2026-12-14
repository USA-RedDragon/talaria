//go:build unix

package device

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/USA-RedDragon/talaria/internal/fstrack"
)

func TestTraceMessageKeepsExistingTopsWithSizes(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "d", "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "d", "sub", "f"), make([]byte, 100), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "file"), make([]byte, 7), 0o600); err != nil {
		t.Fatal(err)
	}
	uid := uint32(os.Getuid()) //nolint:gosec // a uid
	rep := &fstrack.Report{Mode: fstrack.ModeLSM, Result: fstrack.Result{Created: []fstrack.Top{
		{Path: filepath.Join(home, "d"), UID: uid, UIDs: []uint32{uid}},
		{Path: filepath.Join(home, "file"), UID: uid, UIDs: []uint32{uid}},
		{Path: filepath.Join(home, "gone"), UID: uid, UIDs: []uint32{uid}},
	}}}
	tr := traceMessage(rep, traceContext{uid: uid, roots: []string{home}})
	if tr.Mode != fstrack.ModeLSM || len(tr.Created) != 2 || tr.More != 0 || tr.Lost != 0 {
		t.Fatalf("trace %+v", tr)
	}
	d, f := tr.Created[0], tr.Created[1]
	if !d.Dir || d.Size < 100 || d.Sudo || f.Dir || f.Size != 7 || f.UID != uid {
		t.Errorf("created %+v", tr.Created)
	}
}

func TestTraceMessageMarksOtherUsersPathsAsSudo(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	for _, n := range []string{"mixed", "root"} {
		if err := os.Mkdir(filepath.Join(home, n), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	uid := uint32(os.Getuid()) //nolint:gosec // a uid
	rep := &fstrack.Report{Mode: "fentry", Result: fstrack.Result{Created: []fstrack.Top{
		{Path: filepath.Join(home, "mixed"), UID: uid, UIDs: []uint32{0, uid}},
		{Path: filepath.Join(home, "root"), UID: 0, UIDs: []uint32{0}},
	}}}
	tr := traceMessage(rep, traceContext{uid: uid + 1, roots: []string{home}})
	for _, c := range tr.Created {
		if !c.Sudo {
			t.Errorf("%s is not marked sudo", c.Path)
		}
	}
	tr = traceMessage(rep, traceContext{uid: uid, roots: []string{home}})
	if !tr.Created[0].Sudo || !tr.Created[1].Sudo || tr.Created[1].UID != 0 {
		t.Errorf("created %+v", tr.Created)
	}
}

func TestTraceMessageCapsAndPutsPathsInRootsFirst(t *testing.T) {
	t.Parallel()
	home, other := t.TempDir(), t.TempDir()
	tops := make([]fstrack.Top, 0, maxTraceTops+11)
	for i := range maxTraceTops + 10 {
		p := filepath.Join(other, "x"+strconv.Itoa(i))
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		tops = append(tops, fstrack.Top{Path: p})
	}
	mine := filepath.Join(home, "mine")
	if err := os.WriteFile(mine, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tops = append(tops, fstrack.Top{Path: mine})
	tr := traceMessage(&fstrack.Report{Result: fstrack.Result{Created: tops}, Lost: 2, Incomplete: true},
		traceContext{roots: []string{home}})
	if len(tr.Created) != maxTraceTops || tr.More != 11 || tr.Created[0].Path != mine || tr.Lost != 2 || !tr.Incomplete {
		t.Errorf("len %d more %d first %q lost %d incomplete %v", len(tr.Created), tr.More, tr.Created[0].Path, tr.Lost,
			tr.Incomplete)
	}
}

func TestTraceMessageCarriesPathsTheCommandMadeAndRemoved(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	uid := uint32(os.Getuid()) //nolint:gosec // a uid
	gone := filepath.Join(home, ".cache", "build")
	rep := &fstrack.Report{Mode: fstrack.ModeLSM, Result: fstrack.Result{Vanished: []fstrack.Top{
		{Path: gone, UID: uid, UIDs: []uint32{uid}},
		{Path: "relative", UID: uid},
	}}}
	tr := traceMessage(rep, traceContext{uid: uid, roots: []string{home}})
	if len(tr.Created) != 0 || len(tr.Vanished) != 1 || tr.Vanished[0].Path != gone || tr.Vanished[0].UID != uid {
		t.Fatalf("trace %+v", tr)
	}
}
