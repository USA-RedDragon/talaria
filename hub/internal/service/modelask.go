package service

import (
	"encoding/json"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

// modelAskTTL is how long the hub keeps a model pick's confirmation that
// nobody answered. Hermes asks again when a viewer attaches, so a record
// that outlives this is one nobody is waiting on.
const modelAskTTL = 30 * time.Minute

// modelAskEvent reads a session.updated payload: whether it is the
// question Hermes put to a model pick (ask), or the end of one (settled:
// a model pick that applied, was deferred, refused or replaced it).
func modelAskEvent(typ string, payload json.RawMessage) (ask, settled bool) {
	if typ != gateway.UpdatedEvent {
		return false, false
	}
	var p struct {
		Operation string `json:"operation"`
		Status    string `json:"status"`
		Confirm   string `json:"confirm"`
	}
	if json.Unmarshal(payload, &p) != nil || p.Operation != gateway.OpModel {
		return false, false
	}
	if p.Status == gateway.StatusConfirmationRequired && p.Confirm != "" {
		return true, false
	}
	return false, true
}

// trackModelAsk keeps the one pending confirmation of a model pick, the
// record the page's "Model switch needs your OK" tag and its question
// both come from. A question sets it, any later model event ends it.
// ls.mu is held.
func (ls *live) trackModelAsk(ev gateway.Event) {
	ask, settled := modelAskEvent(ev.Type, ev.Payload)
	switch {
	case ask:
		ls.modelAsk, ls.modelAskAt = slicesClone(ev.Payload), time.Now()
	case settled:
		ls.clearModelAsk()
	}
}

// clearModelAsk ends the pending confirmation. ls.mu is held.
func (ls *live) clearModelAsk() {
	ls.modelAsk, ls.modelAskAt = nil, time.Time{}
}

// askEvent is the pending confirmation as an event for a viewer that
// attaches, or false when none is pending. The question is never kept in
// the replay ring: a replay of old events would ask again after the pick
// was answered. ls.mu is held.
func (ls *live) askEvent() (hub.Event, bool) {
	if ls.modelAsk == nil {
		return hub.Event{}, false
	}
	if time.Since(ls.modelAskAt) > modelAskTTL {
		ls.clearModelAsk()
		return hub.Event{}, false
	}
	return hub.Event{Seq: ls.seq, Kind: gateway.UpdatedEvent, Data: ls.modelAsk, At: ls.modelAskAt.UnixMilli()}, true
}

// noteModelAsk records the question a model pick got as the answer to the
// request itself (no event comes with it). ls.mu is held.
func (ls *live) noteModelAsk(provider, model string, res gateway.MutateResult) {
	raw, err := json.Marshal(map[string]any{
		"operation": gateway.OpModel, "status": gateway.StatusConfirmationRequired, "confirm": res.Confirm,
		"confirm_message": res.ConfirmMessage, "target_model": model, "target_provider": provider})
	if err != nil {
		return
	}
	ls.modelAsk, ls.modelAskAt = raw, time.Now()
}

func slicesClone(b json.RawMessage) json.RawMessage { return append(json.RawMessage(nil), b...) }
