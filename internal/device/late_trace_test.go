package device //nolint:testpackage // verify the byte budget of the on-disk spool

import (
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/protocol"
)

func TestLateSpoolEvictsOnlyEnoughOldReportsToFit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	q, err := openLateTraceSpool(dir)
	if err != nil {
		t.Fatal(err)
	}
	trace := &protocol.Trace{Mode: "lsm", Created: make([]protocol.TracedPath, 450)}
	for i := range trace.Created {
		trace.Created[i] = protocol.TracedPath{Path: "/" + strings.Repeat("a", 4090) + strconv.Itoa(i)}
	}
	const n = 5
	items := make([]lateTraceItem, n)
	for i := range items {
		items[i] = lateTraceItem{lateTraceKey: lateTraceKey{Device: "d_pc", ID: strconv.Itoa(i)}, Queued: time.Now(), Trace: trace}
	}
	if err := q.save(items); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(q.path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Size() > lateTraceBytes {
		t.Fatalf("late spool is %d bytes, exceeds %d", info.Size(), lateTraceBytes)
	}
	reopened, err := openLateTraceSpool(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, n)
	for _, item := range reopened.snapshot() {
		got = append(got, item.ID)
	}
	if want := []string{"1", "2", "3", "4"}; !slices.Equal(got, want) {
		t.Fatalf("retained reports %v, want %v", got, want)
	}
}
