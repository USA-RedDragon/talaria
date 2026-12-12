package fstrack

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/USA-RedDragon/talaria/internal/fstrack/bpfobj"
	"github.com/cilium/ebpf"
	"github.com/cilium/ebpf/link"
	"github.com/cilium/ebpf/ringbuf"
)

// DefaultRingSize is the size of the programs' ring buffer: room for
// about 14,000 events that the service has not read yet.
const DefaultRingSize = 64 << 20

// LoadOptions configure Load.
type LoadOptions struct {
	// Mode is ModeLSM, ModeFentry, or "" to pick: BPF LSM when the kernel
	// runs it, else fentry.
	Mode string
	// RingSize is the ring buffer's size in bytes, a power of two;
	// DefaultRingSize for 0.
	RingSize uint32
	// LSMFile lists the kernel's active LSMs; /sys/kernel/security/lsm by
	// default.
	LSMFile string
}

type bpfSource struct {
	mode  string
	objs  *ebpf.Collection
	links []link.Link
	rd    *ringbuf.Reader
	watch *ebpf.Map
	seq   *ebpf.Map
	armed *ebpf.Map

	mu sync.Mutex
	n  uint64
}

// BPFLSMActive reports whether the kernel runs the bpf LSM, from the list
// in file (/sys/kernel/security/lsm by default).
func BPFLSMActive(file string) bool {
	if file == "" {
		file = "/sys/kernel/security/lsm"
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return false
	}
	for l := range strings.SplitSeq(strings.TrimSpace(string(data)), ",") {
		if l == "bpf" {
			return true
		}
	}
	return false
}

// Load loads and attaches the programs. Without a mode it tries BPF LSM
// when the kernel runs it, then fentry. The error says why neither works.
func Load(o LoadOptions) (Source, error) {
	if o.RingSize == 0 {
		o.RingSize = DefaultRingSize
	}
	if o.RingSize&(o.RingSize-1) != 0 || o.RingSize < 1<<16 {
		return nil, fmt.Errorf("ring size %d is not a power of two of at least 64 KiB", o.RingSize)
	}
	if _, err := os.Stat("/sys/kernel/btf/vmlinux"); err != nil {
		return nil, errors.New("the kernel has no BTF (/sys/kernel/btf/vmlinux); it needs CONFIG_DEBUG_INFO_BTF")
	}
	modes := []string{o.Mode}
	if o.Mode == "" {
		modes = []string{ModeFentry}
		if BPFLSMActive(o.LSMFile) {
			modes = []string{ModeLSM, ModeFentry}
		}
	}
	var errs []error
	for _, m := range modes {
		src, err := load(m, o.RingSize)
		if err == nil {
			return src, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", m, err))
	}
	return nil, errors.Join(errs...)
}

func load(mode string, ring uint32) (*bpfSource, error) {
	var prefix string
	switch mode {
	case ModeLSM:
		prefix = "lsm/"
	case ModeFentry:
		prefix = "fentry/"
	default:
		return nil, fmt.Errorf("unknown mode %q", mode)
	}
	spec, err := bpfobj.LoadFstrack()
	if err != nil {
		return nil, err
	}
	for name, p := range spec.Programs {
		hook := strings.HasPrefix(p.SectionName, "lsm/") || strings.HasPrefix(p.SectionName, "fentry/")
		if hook && !strings.HasPrefix(p.SectionName, prefix) {
			delete(spec.Programs, name)
		}
	}
	spec.Maps["events"].MaxEntries = ring
	coll, err := ebpf.NewCollection(spec)
	if err != nil {
		var ve *ebpf.VerifierError
		if errors.As(err, &ve) {
			return nil, fmt.Errorf("the kernel's verifier rejected the programs: %w", ve)
		}
		return nil, err
	}
	s := &bpfSource{mode: mode, objs: coll, watch: coll.Maps["watched"], seq: coll.Maps["seq"], armed: coll.Maps["armed"]}
	for name, p := range spec.Programs {
		prog := coll.Programs[name]
		var l link.Link
		if strings.HasPrefix(p.SectionName, "lsm/") {
			l, err = link.AttachLSM(link.LSMOptions{Program: prog})
		} else {
			l, err = link.AttachTracing(link.TracingOptions{Program: prog})
		}
		if err != nil {
			_ = s.Close()
			return nil, fmt.Errorf("attach %s: %w", p.SectionName, err)
		}
		s.links = append(s.links, l)
	}
	s.rd, err = ringbuf.NewReader(coll.Maps["events"])
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func (s *bpfSource) Mode() string { return s.mode }

func (s *bpfSource) Read() (Event, error) {
	for {
		rec, err := s.rd.Read()
		if err != nil {
			if errors.Is(err, ringbuf.ErrClosed) || errors.Is(err, os.ErrClosed) {
				return Event{}, ErrClosed
			}
			return Event{}, err
		}
		e, err := Parse(rec.RawSample)
		if err == nil {
			return e, nil
		}
	}
}

// arm sets how many watches userspace registered; the programs adopt new
// cgroups only while it is not 0.
func (s *bpfSource) arm(delta int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n = uint64(int64(s.n) + int64(delta)) //nolint:gosec // never below 0: it counts registered watches
	_ = s.armed.Update(uint32(0), s.n, ebpf.UpdateAny)
}

func (s *bpfSource) Watch(cg uint64) error {
	if err := s.watch.Update(cg, bpfobj.FstrackWatchval{}, ebpf.UpdateNoExist); err != nil {
		return err
	}
	s.arm(1)
	return nil
}

func (s *bpfSource) Unwatch(cg uint64) (uint64, error) {
	var v bpfobj.FstrackWatchval
	if err := s.watch.Lookup(cg, &v); err != nil {
		return 0, err
	}
	if v.Adopted == 0 {
		s.arm(-1)
	}
	return v.Lost, s.watch.Delete(cg)
}

func (s *bpfSource) Seq() (uint64, error) {
	var v uint64
	err := s.seq.Lookup(uint32(0), &v)
	return v, err
}

func (s *bpfSource) Close() error {
	var errs []error
	if s.rd != nil {
		errs = append(errs, s.rd.Close())
	}
	for _, l := range s.links {
		errs = append(errs, l.Close())
	}
	s.objs.Close()
	return errors.Join(errs...)
}
