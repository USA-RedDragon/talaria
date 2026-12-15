package service

import (
	"maps"
	"slices"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// offer never blocks the subscriber. A resume's reply and the gateway's
// event writer can race in either order. Ignore frames already represented
// in the snapshot, including any still on the wire when it arrived.
func (v *viewer) offer(e hub.Event) bool {
	switch {
	case e.Kind == hub.KindSnapshot:
		v.waiting = nil
		v.through = hub.Cursor{}
	case v.waiting != nil:
		if len(v.waiting) >= cap(v.ch) {
			return false
		}
		v.waiting = append(v.waiting, e)
		return true
	case !v.through.IsZero() && !e.Cursor.IsZero():
		if e.Cursor.Epoch == v.through.Epoch && e.Cursor.Seq <= v.through.Seq {
			return true
		}
		v.through = hub.Cursor{}
	}
	select {
	case v.ch <- e:
		return true
	default:
		return false
	}
}

// joinLocked refreshes a newcomer without tearing down the subscription
// under the readers already here. Only the new reader waits for the RPC.
func (ls *live) joinLocked(v *viewer) {
	v.waiting = []hub.Event{}
	if ls.joining {
		// Another opener may already be past the read's watermark. Keep
		// everything the first waiter has collected, not just later arrivals.
		for other := range ls.viewers {
			if other.waiting != nil {
				v.waiting = append(v.waiting, other.waiting...)
				break
			}
		}
		return
	}
	ls.joining = ls.b.svc.background(ls.joinReaders)
}

func (ls *live) joinReaders() {
	ls.opMu.Lock()
	defer ls.opMu.Unlock()
	events, through := ls.readView()
	ls.mu.Lock()
	defer ls.mu.Unlock()
	ls.joining = false
	for v := range ls.viewers {
		if v.waiting == nil {
			continue
		}
		if len(events) == 0 || !v.join(events, through) {
			// A failed read or a full queue asks just this reader to reconnect.
			delete(ls.viewers, v)
			v.closed = true
			close(v.ch)
		} else if ls.gwSeq >= through.Seq {
			// Future hub-local events share the last gateway sequence.
			v.through = hub.Cursor{}
		}
	}
	if len(ls.viewers) == 0 {
		ls.idleLocked()
	}
}

func (v *viewer) join(events []hub.Event, through hub.Cursor) bool {
	waiting := v.waiting
	for _, e := range events {
		if !v.offer(e) {
			return false
		}
	}
	v.through = through
	for _, e := range waiting {
		if !v.offer(e) {
			return false
		}
	}
	return true
}

// session.resume on the same connection returns its existing subscription.
// Project the reply on a private live so replayTurn cannot rewind the
// running turn's sequence, reload its inputs or rebroadcast its events.
func (ls *live) readView() ([]hub.Event, hub.Cursor) {
	b, c := ls.b, ls.client
	if !alive(c) || b.resumeBackoff(ls.id) != nil {
		return nil, hub.Cursor{}
	}
	ctx, cancel := b.longTimeout(b.svc.ctx)
	defer cancel()
	var snap gateway.Snapshot
	err := c.Call(ctx, gateway.MethodSessionResume, b.resumeParams(ctx, c, ls.id), &snap)
	if b.noteResume(ls.id, err) != nil {
		return nil, hub.Cursor{}
	}
	view := b.prepareView(ctx, c, ls, snap)
	render := newLive(b, ls.id)
	render.projection = []hub.Event{}
	render.epoch, render.gwSeq = snap.ReplayEpoch, snap.LastSequence
	render.setInputs(snap.Pending)
	b.holdMu.Lock()
	defer b.holdMu.Unlock()
	ls.mu.Lock()
	render.prompts = maps.Clone(ls.prompts)
	render.questions = slices.Clone(ls.questions)
	render.cmds = slices.Clone(ls.cmds)
	ask, ok := ls.askEvent()
	ls.mu.Unlock()
	render.showSnapshot(snap, view)
	if ok {
		render.broadcast(ask)
	}
	return render.projection, hub.Cursor{Epoch: epochTag(snap.ReplayEpoch), Seq: snap.LastSequence}
}
