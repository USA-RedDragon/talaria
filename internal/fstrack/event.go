// Package fstrack attributes the files a command creates to it, exactly,
// with eBPF programs that a small root service (talaria-fstrack) loads once
// for every user. The service watches only the cgroups (systemd scopes) its
// clients register and that each client's user owns, and reports per watch
// the paths the processes in it created or replaced.
package fstrack

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

// Op is a file system operation.
type Op uint32

// The operations the programs report.
const (
	OpOpenCreate Op = 1
	OpMkdir      Op = 2
	OpMknod      Op = 3
	OpSymlink    Op = 4
	OpLink       Op = 5
	OpRename     Op = 6
	OpUnlink     Op = 7
	OpRmdir      Op = 8
)

// String names the operation for reports.
func (o Op) String() string {
	switch o {
	case OpOpenCreate:
		return "open"
	case OpMkdir:
		return "mkdir"
	case OpMknod:
		return "mknod"
	case OpSymlink:
		return "symlink"
	case OpLink:
		return "link"
	case OpRename:
		return "rename"
	case OpUnlink:
		return "unlink"
	case OpRmdir:
		return "rmdir"
	}
	return "unknown"
}

// Kind says whether an event is an attempt, from the hook before the
// operation, or the operation's result.
type Kind uint32

// The event kinds.
const (
	KindAttempt Kind = 1
	KindResult  Kind = 2
	// KindCgMkdir and KindCgRmdir report a cgroup made or removed while a
	// watch is active; Cgroup is its id and Path its path.
	KindCgMkdir Kind = 3
	KindCgRmdir Kind = 4
)

// Flags of an attempt.
const (
	// FlagTargetExisted is set when a rename or link target name existed.
	FlagTargetExisted uint32 = 1
	// FlagExchange is set for a rename that swaps two names.
	FlagExchange uint32 = 2
)

// HeaderSize is the size of an event's fixed part (struct hdr in
// bpf/fstrack.bpf.c).
const HeaderSize = 72

// ErrBadEvent is returned for an event that does not have the layout of
// the programs.
var ErrBadEvent = errors.New("malformed fstrack event")

// Event is one record of the programs' ring buffer.
type Event struct {
	Seq    uint64
	Cgroup uint64
	Ret    int64
	Kind   Kind
	Op     Op
	// TID is the thread, PID the process.
	TID, PID uint32
	UID      uint32
	Flags    uint32
	Comm     string
	// Path and Path2 are the paths of an attempt; Path2 only for rename.
	Path, Path2 string
}

// Parse decodes one ring buffer record.
func Parse(b []byte) (Event, error) {
	if len(b) < HeaderSize {
		return Event{}, fmt.Errorf("%w: %d bytes", ErrBadEvent, len(b))
	}
	le := binary.LittleEndian
	e := Event{
		Seq:    le.Uint64(b[0:]),
		Cgroup: le.Uint64(b[8:]),
		Ret:    int64(le.Uint64(b[16:])), //nolint:gosec // the kernel's signed value
		Kind:   Kind(le.Uint32(b[24:])),
		Op:     Op(le.Uint32(b[28:])),
		TID:    le.Uint32(b[32:]),
		PID:    le.Uint32(b[36:]),
		UID:    le.Uint32(b[40:]),
		Flags:  le.Uint32(b[44:]),
	}
	comm := b[56:72]
	if i := bytes.IndexByte(comm, 0); i >= 0 {
		comm = comm[:i]
	}
	e.Comm = string(comm)
	data := b[HeaderSize:]
	var err error
	if e.Path, err = slice(data, le.Uint16(b[48:]), le.Uint16(b[50:])); err != nil {
		return Event{}, err
	}
	if e.Path2, err = slice(data, le.Uint16(b[52:]), le.Uint16(b[54:])); err != nil {
		return Event{}, err
	}
	return e, nil
}

func slice(data []byte, off, n uint16) (string, error) {
	if n == 0 {
		return "", nil
	}
	end := int(off) + int(n)
	if end > len(data) {
		return "", fmt.Errorf("%w: path at %d+%d of %d bytes", ErrBadEvent, off, n, len(data))
	}
	return string(data[off:end]), nil
}

// Pairer turns attempts and results into confirmed changes. An attempt
// waits, per thread, for the result of the same operation; a thread does
// one such operation at a time, and the hook always runs right before the
// vfs call. An open that created its file needs no result.
type Pairer struct {
	pending map[uint32]Event
}

// Add takes one event and returns the change it confirms, if any.
func (p *Pairer) Add(e Event) (Change, bool) {
	if e.Kind == KindAttempt {
		if e.Op == OpOpenCreate {
			return change(e), true
		}
		if p.pending == nil {
			p.pending = map[uint32]Event{}
		}
		p.pending[e.TID] = e
		return Change{}, false
	}
	a, ok := p.pending[e.TID]
	if !ok || a.Op != e.Op {
		return Change{}, false
	}
	delete(p.pending, e.TID)
	if e.Ret != 0 {
		return Change{}, false
	}
	return change(a), true
}

// Sweep drops the attempts older than sequence number before: their
// operation failed before its vfs call, so no result comes.
func (p *Pairer) Sweep(before uint64) {
	for tid, a := range p.pending {
		if a.Seq < before {
			delete(p.pending, tid)
		}
	}
}

// Pending is how many attempts wait for their result.
func (p *Pairer) Pending() int { return len(p.pending) }

func change(a Event) Change {
	return Change{
		Op: a.Op, Path: a.Path, Path2: a.Path2,
		Existed: a.Flags&FlagTargetExisted != 0, Exchange: a.Flags&FlagExchange != 0,
		UID: a.UID, PID: a.PID, Comm: a.Comm, Cgroup: a.Cgroup,
	}
}
