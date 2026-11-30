package created_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/USA-RedDragon/talaria/internal/created"
)

func mkdirs(t *testing.T, paths ...string) {
	t.Helper()
	for _, p := range paths {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func write(t *testing.T, p, body string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func names(ps []created.Path) []string {
	out := make([]string, 0, len(ps))
	for _, p := range ps {
		out = append(out, p.Path)
	}
	return out
}

func newTracker(t *testing.T, opts created.Options) *created.Tracker {
	t.Helper()
	tr := created.New(opts)
	if tr == nil {
		t.Skip("inotify unavailable")
	}
	t.Cleanup(tr.Close)
	return tr
}

func TestRecordsTopMostNewPaths(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	repo := filepath.Join(home, "Projects", "repo")
	mkdirs(t, filepath.Join(home, ".cache", "old"), filepath.Join(repo, "src"))
	write(t, filepath.Join(repo, "src", "main.go"), "package main\n")
	tr := newTracker(t, created.Options{Home: home})

	tr.Begin("c1", nil)
	mkdirs(t, filepath.Join(home, ".cache", "x", "y", "z"))
	write(t, filepath.Join(home, ".cache", "x", "y", "z", "f"), "12345")
	mkdirs(t, filepath.Join(home, ".cache", "old", "inside"))
	write(t, filepath.Join(repo, "src", "main.go"), "package main // changed\n")
	write(t, filepath.Join(repo, "src", "new.go"), "package main\n")
	write(t, filepath.Join(home, "notes.txt"), "hi")
	mkdirs(t, filepath.Join(home, "Projects", "fresh", "a"))
	gone := filepath.Join(home, ".cache", "gone")
	mkdirs(t, gone)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	got, dropped := tr.End("c1")

	want := []string{
		filepath.Join(home, ".cache", "x"),
		filepath.Join(home, "Projects", "fresh"),
		filepath.Join(repo, "src", "new.go"),
		filepath.Join(home, "notes.txt"),
	}
	slices.Sort(want)
	if !slices.Equal(names(got), want) || dropped != 0 {
		t.Fatalf("got %v (dropped %d), want %v", names(got), dropped, want)
	}
	for _, p := range got {
		if p.Path == filepath.Join(home, ".cache", "x") && (!p.Dir || p.Size != 5) {
			t.Fatalf("~/.cache/x: %+v, want a dir of 5 bytes", p)
		}
	}
}

func TestExistingPathsAreNeverRecorded(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	repo := filepath.Join(home, "Projects", "repo")
	mkdirs(t, repo)
	file := filepath.Join(repo, "a.txt")
	write(t, file, "old")
	tr := newTracker(t, created.Options{Home: home})

	tr.Begin("c1", nil)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	write(t, file, "recreated")
	tmp := filepath.Join(repo, ".a.txt.tmp")
	write(t, tmp, "atomic")
	if err := os.Rename(tmp, file); err != nil {
		t.Fatal(err)
	}
	got, _ := tr.End("c1")
	if len(got) != 0 {
		t.Fatalf("got %v, want nothing", names(got))
	}
}

func TestBoundFolderAndSharedWindow(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	bound := filepath.Join(t.TempDir(), "work")
	mkdirs(t, filepath.Join(home, "Projects"), bound)
	tr := newTracker(t, created.Options{Home: home})

	tr.Begin("c1", []string{bound})
	write(t, filepath.Join(bound, "only-c1"), "x")
	tr.Begin("c2", nil)
	write(t, filepath.Join(bound, "both"), "x")
	c2, _ := tr.End("c2")
	c1, _ := tr.End("c1")

	if !slices.Equal(names(c2), []string{filepath.Join(bound, "both")}) || !c2[0].Shared {
		t.Fatalf("c2: %+v", c2)
	}
	if !slices.Equal(names(c1), []string{filepath.Join(bound, "both"), filepath.Join(bound, "only-c1")}) {
		t.Fatalf("c1: %+v", c1)
	}
	if !c1[0].Shared || c1[1].Shared {
		t.Fatalf("c1 shared flags: %+v", c1)
	}
}

func TestWatchBudgetDegrades(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	deep := filepath.Join(home, "Projects", "repo", "deep")
	mkdirs(t, filepath.Join(home, ".cache"), deep)
	tr := newTracker(t, created.Options{Home: home, MaxWatches: 3})

	tr.Begin("c1", nil)
	mkdirs(t, filepath.Join(home, ".cache", "x"))
	write(t, filepath.Join(deep, "unseen"), "x")
	got, _ := tr.End("c1")
	if !slices.Contains(names(got), filepath.Join(home, ".cache", "x")) {
		t.Fatalf("got %v, want ~/.cache/x", names(got))
	}
	if slices.Contains(names(got), filepath.Join(deep, "unseen")) {
		t.Fatalf("got %v: past the budget nothing deeper is watched", names(got))
	}
}

func TestMaxPaths(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	mkdirs(t, filepath.Join(home, ".cache"))
	tr := newTracker(t, created.Options{Home: home, MaxPaths: 2})
	tr.Begin("c1", nil)
	for _, n := range []string{"a", "b", "c", "d"} {
		write(t, filepath.Join(home, ".cache", n), n)
	}
	got, dropped := tr.End("c1")
	if len(got) != 2 || dropped != 2 {
		t.Fatalf("got %v, dropped %d", names(got), dropped)
	}
}

func TestNilTracker(t *testing.T) {
	t.Parallel()
	var tr *created.Tracker
	tr.Begin("x", nil)
	if got, n := tr.End("x"); got != nil || n != 0 {
		t.Fatal(got, n)
	}
	tr.Close()
}
