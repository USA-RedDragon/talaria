//go:build unix

package device_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/executor"
	"github.com/USA-RedDragon/talaria/protocol"
	"github.com/coder/websocket"
)

const procOwnerID = "fedcba9876543210fedcba9876543210"

func askProcOwners(t *testing.T, capabilities []string, sp *executor.Spool, pids []int) protocol.ProcOwnerResult {
	t.Helper()
	var res protocol.ProcOwnerResult
	done := make(chan struct{})
	f := &fakeHub{capabilities: capabilities, handler: func(ctx context.Context, conn *websocket.Conn, _ protocol.Hello) {
		writeJSON(ctx, conn, protocol.ProcOwner{Type: protocol.TypeProcOwner, ID: procOwnerID, PIDs: pids})
		for {
			typ, data, err := readMsg(ctx, conn)
			if err != nil {
				t.Errorf("read: %v", err)
				break
			}
			if typ == protocol.TypeProcOwnerResult {
				if err := json.Unmarshal(data, &res); err != nil {
					t.Errorf("result: %v", err)
				}
				break
			}
		}
		close(done)
		<-ctx.Done()
	}}
	opts := options(t, serve(t, f).URL, t.TempDir())
	opts.Spool = sp
	start(t, opts)
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("no proc_owner_result")
	}
	return res
}

func TestProcOwnerAnswersFromTheSpoolRecords(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	exe, _ := os.Executable()
	sp, err := executor.NewSpool(filepath.Join(base, "commands"), exe, nil)
	if err != nil {
		t.Fatal(err)
	}
	proc := t.TempDir()
	sp.ProcRoot = proc
	const unit = "talaria-cmd-0123456789abcdef.scope"
	if err := os.MkdirAll(filepath.Join(proc, "321"), 0o700); err != nil {
		t.Fatal(err)
	}
	cg := "0::/user.slice/user@1000.service/app.slice/" + unit + "\n"
	if err := os.WriteFile(filepath.Join(proc, "321", "cgroup"), []byte(cg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sp.RecordOwner(unit, executor.Owner{Chat: "chat-1", By: "sa-0-a", Session: "s-1"}); err != nil {
		t.Fatal(err)
	}
	res := askProcOwners(t, []string{protocol.CapabilityProcOwner}, sp, []int{321, 322})
	if !res.OK || len(res.Procs) != 2 {
		t.Fatalf("got %+v", res)
	}
	if got := res.Procs[0]; got.PID != 321 || got.Unit != unit || got.Chat != "chat-1" || got.By != "sa-0-a" || got.Session != "s-1" {
		t.Errorf("pid 321: %+v", got)
	}
	if got := res.Procs[1]; got.PID != 322 || got.Unit != "" || got.Chat != "" {
		t.Errorf("pid 322: %+v", got)
	}
}

func TestProcOwnerIsRefusedOnALegWithoutTheCapability(t *testing.T) {
	t.Parallel()
	res := askProcOwners(t, nil, nil, []int{1})
	if res.OK || res.Code != protocol.FileRefused {
		t.Fatalf("got %+v", res)
	}
}
