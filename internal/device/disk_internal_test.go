//go:build unix

package device

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/USA-RedDragon/talaria/internal/allowlist"
	"github.com/USA-RedDragon/talaria/internal/executor"
)

const alice = "/home/alice"

func TestDiskPathsCoverHomeSpoolAndRoots(t *testing.T) {
	t.Parallel()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	allow, err := allowlist.New([]string{root})
	if err != nil {
		t.Fatal(err)
	}
	got := diskPaths(Options{Home: alice, Allow: allow, Spool: &executor.Spool{Dir: "/state/commands"}})
	want := []string{alice, "/state/commands", root}
	if !slices.Equal(got, want) {
		t.Fatalf("paths = %v, want %v", got, want)
	}
	if got := diskPaths(Options{Home: alice, Allow: allow}); !slices.Equal(got, []string{alice, root}) {
		t.Fatalf("paths without a spool = %v", got)
	}
}

func TestWorstDiskIsTheLowestShareOnDistinctFileSystems(t *testing.T) {
	t.Parallel()
	stats := map[string]DiskStat{
		"/a": {Free: 900, Total: 1000, FS: "x"},
		"/b": {Free: 50, Total: 100, FS: "y"},  // 50%, but 50 bytes
		"/c": {Free: 20, Total: 1000, FS: "z"}, // 2%
		"/d": {Free: 1, Total: 1000, FS: "z"},  // same fs as /c: ignored
		"/e": {Free: 0, Total: 0, FS: "w"},     // no size: ignored
	}
	stat := func(p string) (DiskStat, error) { return stats[p], nil }
	got, ok := worstDisk([]string{"/a", "/b", "/c", "/d", "/e"}, stat)
	if !ok || got.Path != "/c" || got.Free != 20 || got.Total != 1000 {
		t.Fatalf("worst = %+v, %v", got, ok)
	}
	if _, ok := worstDisk(nil, stat); ok {
		t.Fatal("worst of nothing reported")
	}
}
