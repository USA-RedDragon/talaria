package fstrack_test

import (
	"encoding/binary"
	"errors"
	"testing"

	"github.com/USA-RedDragon/talaria/internal/fstrack"
)

// raw builds an event as the BPF programs lay it out.
func raw(e fstrack.Event) []byte {
	b := make([]byte, fstrack.HeaderSize)
	le := binary.LittleEndian
	le.PutUint64(b[0:], e.Seq)
	le.PutUint64(b[8:], e.Cgroup)
	le.PutUint64(b[16:], uint64(e.Ret)) //nolint:gosec // the kernel's two's complement
	le.PutUint32(b[24:], uint32(e.Kind))
	le.PutUint32(b[28:], uint32(e.Op))
	le.PutUint32(b[32:], e.TID)
	le.PutUint32(b[36:], e.PID)
	le.PutUint32(b[40:], e.UID)
	le.PutUint32(b[44:], e.Flags)
	copy(b[56:72], e.Comm)
	if e.Path != "" {
		const off = 3 // not at the start, as the dentry walk writes them
		b = append(b, make([]byte, off)...)
		le.PutUint16(b[48:], off)
		le.PutUint16(b[50:], uint16(len(e.Path))) //nolint:gosec // short test paths
		b = append(b, e.Path...)
		b = append(b, 0)
	}
	if e.Path2 != "" {
		le.PutUint16(b[52:], uint16(len(b)-fstrack.HeaderSize)) //nolint:gosec // short test paths
		le.PutUint16(b[54:], uint16(len(e.Path2)))              //nolint:gosec // short test paths
		b = append(b, e.Path2...)
		b = append(b, 0)
	}
	return b
}

func TestParseRoundTrip(t *testing.T) {
	t.Parallel()
	want := fstrack.Event{Seq: 9, Cgroup: 77, Ret: -17, Kind: fstrack.KindAttempt, Op: fstrack.OpRename, TID: 5, PID: 4,
		UID: 1000, Flags: fstrack.FlagTargetExisted, Comm: "mv", Path: "/a/b", Path2: "/a/c"}
	got, err := fstrack.Parse(raw(want))
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
}

func TestParseRejectsShortAndOutOfRange(t *testing.T) {
	t.Parallel()
	if _, err := fstrack.Parse(make([]byte, 10)); !errors.Is(err, fstrack.ErrBadEvent) {
		t.Errorf("short: %v", err)
	}
	b := raw(fstrack.Event{Kind: fstrack.KindAttempt, Op: fstrack.OpMkdir, Path: "/x"})
	binary.LittleEndian.PutUint16(b[50:], 500)
	if _, err := fstrack.Parse(b); !errors.Is(err, fstrack.ErrBadEvent) {
		t.Errorf("out of range: %v", err)
	}
}

func attempt(tid uint32, op fstrack.Op, path string) fstrack.Event {
	return fstrack.Event{Kind: fstrack.KindAttempt, Op: op, TID: tid, PID: 1, UID: 1000, Comm: "x", Path: path, Cgroup: 3}
}

func result(tid uint32, op fstrack.Op, ret int64) fstrack.Event {
	return fstrack.Event{Kind: fstrack.KindResult, Op: op, TID: tid, Ret: ret, Cgroup: 3}
}

func TestPairerConfirmsOnlySucceededAttempts(t *testing.T) {
	t.Parallel()
	var p fstrack.Pairer
	if _, ok := p.Add(attempt(1, fstrack.OpMkdir, pathA)); ok {
		t.Fatal("an attempt alone was confirmed")
	}
	c, ok := p.Add(result(1, fstrack.OpMkdir, 0))
	if !ok || c.Path != pathA || c.Op != fstrack.OpMkdir || c.UID != 1000 || c.Cgroup != 3 {
		t.Fatalf("got %+v %v", c, ok)
	}
	p.Add(attempt(1, fstrack.OpMkdir, pathB))
	if _, ok := p.Add(result(1, fstrack.OpMkdir, -17)); ok {
		t.Error("a failed mkdir was confirmed")
	}
	if _, ok := p.Add(result(1, fstrack.OpMkdir, 0)); ok {
		t.Error("a result without an attempt was confirmed")
	}
}

func TestPairerKeepsThreadsApart(t *testing.T) {
	t.Parallel()
	var p fstrack.Pairer
	p.Add(attempt(1, fstrack.OpMkdir, "/w/one"))
	p.Add(attempt(2, fstrack.OpUnlink, "/w/two"))
	if _, ok := p.Add(result(1, fstrack.OpUnlink, 0)); ok {
		t.Error("a result of another op was paired")
	}
	if c, ok := p.Add(result(2, fstrack.OpUnlink, 0)); !ok || c.Path != "/w/two" {
		t.Errorf("thread 2: %+v %v", c, ok)
	}
}

func TestPairerOpenCreateNeedsNoResult(t *testing.T) {
	t.Parallel()
	var p fstrack.Pairer
	c, ok := p.Add(attempt(1, fstrack.OpOpenCreate, pathF))
	if !ok || c.Path != pathF {
		t.Errorf("got %+v %v", c, ok)
	}
}

func TestPairerRenameFlags(t *testing.T) {
	t.Parallel()
	var p fstrack.Pairer
	a := attempt(1, fstrack.OpRename, pathA)
	a.Path2, a.Flags = pathB, fstrack.FlagTargetExisted|fstrack.FlagExchange
	p.Add(a)
	c, ok := p.Add(result(1, fstrack.OpRename, 0))
	if !ok || c.Path2 != pathB || !c.Existed || !c.Exchange {
		t.Errorf("got %+v %v", c, ok)
	}
}

func TestPairerSweepDropsOldAttempts(t *testing.T) {
	t.Parallel()
	var p fstrack.Pairer
	a := attempt(1, fstrack.OpMkdir, pathA)
	a.Seq = 5
	p.Add(a)
	p.Sweep(10)
	if _, ok := p.Add(result(1, fstrack.OpMkdir, 0)); ok {
		t.Error("a swept attempt was paired")
	}
	if p.Pending() != 0 {
		t.Errorf("pending = %d", p.Pending())
	}
}
