package service

import (
	"encoding/json"
	"log/slog"
	"slices"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

const (
	catchUpEpoch       = "epoch"
	catchUpProgress    = "tool.progress"
	catchUpInterleaved = "interleaved"
)

// Exercise the commit seam with the same new pending question in the retained
// catch-up frames and in the resume snapshot. The pinned authority sends both.
// A later sequenced frame confirms which side of the watermark it was applied.
func TestCatchUpSnapshotOrdering(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"pushed", "read-with-push-duplicates", catchUpInterleaved} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			b := &backend{svc: &Service{opts: Options{RingSize: 32}}, log: slog.Default()}
			ls := &live{b: b, id: "synthetic", epoch: catchUpEpoch, gwSeq: 9, pending: true, prompts: map[string]gateway.Prompt{}}
			question := gateway.Prompt{PromptID: "q-one", Kind: gateway.PromptClarify}
			payload, err := json.Marshal(question)
			if err != nil {
				t.Fatal(err)
			}
			start := gateway.Event{Type: catchUpProgress, SessionID: ls.id, Seq: 10, ReplayEpoch: ls.epoch, Payload: json.RawMessage(`{"label":"before"}`)}
			ask := gateway.Event{Type: hub.KindClarifyRequest, SessionID: ls.id, Seq: 11, ReplayEpoch: ls.epoch, Payload: payload}
			end := gateway.Event{Type: catchUpProgress, SessionID: ls.id, Seq: 12, ReplayEpoch: ls.epoch, Payload: json.RawMessage(`{"label":"after"}`)}
			if mode != catchUpInterleaved {
				ls.handleFrom(nil, start)
			}
			ls.handleFrom(nil, ask)
			ls.handleFrom(nil, end)
			snap := gateway.Snapshot{SessionID: ls.id, LastSequence: 11, ReplayEpoch: ls.epoch,
				Prompts: []gateway.Prompt{question, {PromptID: "q-snapshot-only", Kind: gateway.PromptClarify}}}
			var tail []gateway.Event
			switch mode {
			case catchUpInterleaved:
				tail = []gateway.Event{start, end}
			case "read-with-push-duplicates":
				tail = []gateway.Event{start, ask, end}
			default:
				var complete bool
				// A contiguous pushed prefix should require no recovery RPC.
				tail, complete = b.recoverTail(t.Context(), nil, ls, gateway.Cursor{ReplayEpoch: ls.epoch, Seq: 9}, snap)
				if !complete || len(tail) != 0 {
					t.Fatalf("pushed catch-up unexpectedly incomplete: %v, %v", complete, tail)
				}
			}
			ls.finishReplay(snap, tail)
			got := make([]string, 0, len(ls.ring))
			for _, ev := range ls.ring {
				var p struct {
					ID    string `json:"prompt_id"`
					Label string `json:"label"`
				}
				if err := json.Unmarshal(ev.Data, &p); err != nil {
					t.Fatal(err)
				}
				got = append(got, p.ID+p.Label)
			}
			want := []string{"before", "q-one", "q-snapshot-only", "after"}
			if !slices.Equal(got, want) {
				t.Fatalf("published %v; want %v", got, want)
			}
		})
	}
}

// A high last_sequence is not proof the reply was in the returned frames.
// An incomplete range must leave the snapshot path able to install its cut.
func TestCatchUpRejectsAHoleBeforeTheWatermark(t *testing.T) {
	t.Parallel()
	b := &backend{svc: &Service{opts: Options{RingSize: 32}}, log: slog.Default()}
	ls := newLive(b, "synthetic")
	ls.epoch, ls.gwSeq, ls.pending = catchUpEpoch, 9, true
	snap := gateway.Snapshot{SessionID: ls.id, LastSequence: 11, ReplayEpoch: ls.epoch}
	last := gateway.Event{Type: catchUpProgress, SessionID: ls.id, Seq: 11, ReplayEpoch: ls.epoch, Payload: json.RawMessage(`{}`)}
	if ls.finishReplay(snap, []gateway.Event{last}) || !ls.pending || len(ls.ring) != 0 || ls.gwSeq != 9 {
		t.Fatalf("committed an incomplete replay: pending=%t sequence=%d events=%d", ls.pending, ls.gwSeq, len(ls.ring))
	}
}
