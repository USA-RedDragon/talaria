package service

import (
	"fmt"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
)

// An owner from before the pages sends every finished subagent and no total:
// the hub keeps the newest page of them, so the panel never draws them all.
func TestActivityCapsAnOwnerThatDoesNotPage(t *testing.T) {
	t.Parallel()
	rows := make([]gateway.FinishedSubagent, 0, 120)
	for i := range 120 {
		at := float64(i)
		rows = append(rows, gateway.FinishedSubagent{SubagentID: fmt.Sprintf("sa-%03d", i), EndedAt: &at})
	}
	list := gateway.SubagentList{Finished: rows}
	capFinished(&list)
	if len(list.Finished) != 50 || list.FinishedTotal != 120 || list.Finished[0].SubagentID != "sa-119" {
		t.Fatalf("capped = %d of %d, first %s", len(list.Finished), list.FinishedTotal, list.Finished[0].SubagentID)
	}
}
