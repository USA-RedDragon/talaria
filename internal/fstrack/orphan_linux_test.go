package fstrack //nolint:testpackage // exercise the sweep without waiting for the janitor

import (
	"errors"
	"strconv"
	"testing"
	"time"
)

type orphanSource struct{ Source }

func (orphanSource) Seq() (uint64, error)           { return 1, nil }
func (orphanSource) Unwatch(uint64) (uint64, error) { return 3, nil }

func TestSweptWatchCanBeFinishedByItsUID(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"disconnected", "cgroup gone"} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			s := NewServer(orphanSource{}, ServerOptions{CgroupRoot: root, OrphanTTL: time.Hour, GoneTTL: time.Minute})
			cg, age := "/", 2*time.Hour
			if reason == "cgroup gone" {
				cg, age = "/missing.scope", 2*time.Minute
			}
			now := time.Now()
			w := &watch{id: "orphan", uid: 1000, cgroup: cg, cgid: 9, tree: NewTree(2), orphaned: now.Add(-age)}
			s.watches[w.id], s.byCg[w.cgid] = w, w
			s.handle(t.Context(), Event{Seq: 1, Kind: KindAttempt, Op: OpOpenCreate, Cgroup: w.cgid, UID: w.uid, Path: "/first"})
			s.handle(t.Context(), Event{Seq: 2, Kind: KindAttempt, Op: OpOpenCreate, Cgroup: w.cgid, UID: w.uid, Path: "/second"})
			s.handle(t.Context(), Event{Seq: 3, Kind: KindAttempt, Op: OpOpenCreate, Cgroup: w.cgid, UID: w.uid, Path: "/overflow"})
			s.sweepOrphans(t.Context(), now)
			if s.ActiveWatches() != 0 {
				t.Fatal("expired orphan is still watched")
			}
			for _, uid := range []uint32{0, 1001} {
				if r, err := s.endWatch(t.Context(), uid, w.id, false); r != nil || !errors.Is(err, ErrNoWatch) {
					t.Fatalf("UID %d got report %+v, error %v", uid, r, err)
				}
			}
			for range 2 {
				r, err := s.endWatch(t.Context(), w.uid, w.id, false)
				if err != nil {
					t.Fatalf("owner could not finish swept watch: %v", err)
				}
				if len(r.Created) != 2 || r.Created[0].Path != "/first" || r.Lost != 3 || !r.Overflow || !r.Incomplete {
					t.Fatalf("swept report = %+v", r)
				}
			}
		})
	}
}

func TestSweptWatchReportsExpireAndEvictOldest(t *testing.T) {
	t.Parallel()
	s := NewServer(orphanSource{}, ServerOptions{GoneTTL: time.Minute})
	s.low = 1
	now := time.Now()
	for i := range maxRetainedWatches + 1 {
		id := strconv.Itoa(i)
		w := &watch{id: id, uid: 1000, cgroup: "/missing.scope", tree: NewTree(2), orphaned: now.Add(-time.Hour)}
		s.watches[id] = w
		s.sweepOrphans(t.Context(), now.Add(time.Duration(i)*time.Millisecond))
	}
	if _, err := s.endWatch(t.Context(), 1000, "0", false); !errors.Is(err, ErrNoWatch) {
		t.Fatalf("oldest watch was not evicted: %v", err)
	}
	last := strconv.Itoa(maxRetainedWatches)
	if _, err := s.endWatch(t.Context(), 1000, last, false); err != nil {
		t.Fatalf("newest report was not retained: %v", err)
	}
	s.sweepOrphans(t.Context(), now.Add(2*retainedWatchTTL))
	if _, err := s.endWatch(t.Context(), 1000, last, false); !errors.Is(err, ErrNoWatch) {
		t.Fatalf("expired watch was not evicted: %v", err)
	}
}
