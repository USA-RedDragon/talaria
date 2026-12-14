package diskfree_test

import (
	"testing"

	"github.com/USA-RedDragon/talaria/internal/diskfree"
)

func TestUsageOfATempDir(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	free, total, err := diskfree.Usage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if total == 0 || free > total {
		t.Fatalf("free = %d, total = %d", free, total)
	}
	avail, err := diskfree.Available(dir)
	if err != nil {
		t.Fatal(err)
	}
	if avail > total {
		t.Fatalf("available %d > total %d", avail, total)
	}
}

func TestUsageOfAMissingPath(t *testing.T) {
	t.Parallel()
	if _, _, err := diskfree.Usage(t.TempDir() + "/missing/x"); err == nil {
		t.Fatal("no error for a missing path")
	}
}

func TestSameFSOfASiblingDir(t *testing.T) {
	t.Parallel()
	a, b := t.TempDir(), t.TempDir()
	ida, err := diskfree.FSID(a)
	if err != nil || ida == "" {
		t.Fatalf("FSID = %q, %v", ida, err)
	}
	idb, err := diskfree.FSID(b)
	if err != nil || idb != ida {
		t.Fatalf("FSID of a sibling = %q, %v; want %q", idb, err, ida)
	}
}
