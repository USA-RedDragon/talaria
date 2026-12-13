package device

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/USA-RedDragon/talaria/internal/executor"
	"github.com/USA-RedDragon/talaria/protocol"
)

// ownerOf is the executor's owner for the one an exec request carries; a
// field longer than protocol.MaxOwnerField is dropped, not cut.
func ownerOf(o *protocol.Owner) executor.Owner {
	if o == nil {
		return executor.Owner{}
	}
	keep := func(v string) string {
		if len(v) > protocol.MaxOwnerField {
			return ""
		}
		return v
	}
	return executor.Owner{Chat: keep(o.Chat), By: keep(o.By), Session: keep(o.Session)}
}

// procOwnerRequest answers a proc_owner (docs/protocol.md section 4.13)
// from the spool's records and /proc/<pid>/cgroup. It reads only.
func (s *session) procOwnerRequest(ctx context.Context, data []byte) {
	var req protocol.ProcOwner
	if err := json.Unmarshal(data, &req); err != nil || req.ID == "" {
		slog.Warn("Ignoring malformed proc_owner")
		return
	}
	reply := func(res protocol.ProcOwnerResult) {
		res.Type, res.ID = protocol.TypeProcOwnerResult, req.ID
		_ = s.send(ctx, res)
	}
	switch {
	case !s.procOwner:
		reply(protocol.ProcOwnerResult{Code: protocol.FileRefused, Error: "this exec leg has no proc_owner"})
		return
	case len(req.PIDs) == 0 || len(req.PIDs) > protocol.MaxProcOwnerPids:
		reply(protocol.ProcOwnerResult{Code: protocol.FileRefused, Error: "ask about 1 to 64 processes"})
		return
	}
	var found map[int]executor.PidOwner
	if sp := s.c.opts.Spool; sp != nil {
		found = sp.Owners(req.PIDs)
	}
	rows := make([]protocol.ProcOwnerRow, 0, len(req.PIDs))
	for _, pid := range req.PIDs {
		o := found[pid]
		rows = append(rows, protocol.ProcOwnerRow{PID: pid, Unit: o.Unit, Chat: o.Chat, By: o.By, Session: o.Session})
	}
	reply(protocol.ProcOwnerResult{OK: true, Procs: rows})
}
