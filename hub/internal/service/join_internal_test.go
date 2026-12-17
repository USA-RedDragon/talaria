package service

import (
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// A snapshot can beat its last event to the hub, or trailing events can
// arrive while the snapshot is being prepared. Both orders give the same
// reader once-only delivery across the cut.
func TestJoiningReaderCrossesSnapshotWatermarkOnce(t *testing.T) {
	t.Parallel()
	delta := func(seq int64) hub.Event {
		return hub.Event{Kind: hub.KindMessageDelta, Cursor: hub.Cursor{Epoch: "epoch", Seq: seq}}
	}
	for _, before := range []int64{0, 1, 2, 3, 4} {
		v := &viewer{ch: make(chan hub.Event, 6), waiting: []hub.Event{}}
		for i := int64(1); i <= before; i++ {
			if !v.offer(delta(i)) {
				t.Fatal("unexpected overflow")
			}
		}
		if !v.join([]hub.Event{{Kind: hub.KindSnapshot}, delta(1), delta(2)}, delta(2).Cursor) {
			t.Fatal("join failed")
		}
		for i := before + 1; i <= 4; i++ {
			if !v.offer(delta(i)) {
				t.Fatal("unexpected overflow")
			}
		}
		if len(v.ch) != 5 || (<-v.ch).Kind != hub.KindSnapshot {
			t.Fatalf("cut %d: missing or extra events", before)
		}
		for i := int64(1); i <= 4; i++ {
			if got := (<-v.ch).Cursor.Seq; got != i {
				t.Fatalf("cut %d: got %d, want %d", before, got, i)
			}
		}
	}
}

func TestReturningReaderNeedsAnIntactSmallSuffix(t *testing.T) {
	t.Parallel()
	ls := &live{snapshot: hub.Event{Kind: hub.KindSnapshot, Seq: 7}, seq: 9,
		ring: []hub.Event{{Seq: 8, Kind: hub.KindMessageStart}, {Seq: 9, Kind: hub.KindMessageComplete}}}
	if !ls.canReplayParked(7) || !ls.canReplayParked(8) || ls.canReplayParked(6) || ls.canReplayParked(9) || ls.canReplayParked(10) {
		t.Fatal("accepted an unrelated cursor or refused a covered one")
	}
	ls.ring = ls.ring[1:]
	if ls.canReplayParked(7) || !ls.canReplayParked(8) {
		t.Fatal("replay crossed a gap or missed a covered tail")
	}
	ls.ring[0].Data = make([]byte, hub.HeadBytes+1)
	if ls.canReplayParked(8) {
		t.Fatal("oversized replay")
	}
	ls.ring[0] = hub.Event{Seq: 9, Kind: hub.KindInputRead}
	if ls.canReplayParked(8) {
		t.Fatal("replay skipped the stored position of a steer")
	}
}

func TestJoiningReaderHasBoundedBacklog(t *testing.T) {
	t.Parallel()
	v := &viewer{ch: make(chan hub.Event, 1), waiting: []hub.Event{}}
	if !v.offer(hub.Event{Kind: hub.KindMessageDelta}) || v.offer(hub.Event{Kind: hub.KindMessageComplete}) {
		t.Fatal("join backlog did not respect the viewer limit")
	}
}
