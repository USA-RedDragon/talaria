package fstrack_test

import (
	"slices"
	"testing"

	"github.com/USA-RedDragon/talaria/internal/fstrack"
)

// Paths and names the tests share.
const (
	pathA     = "/w/a"
	pathB     = "/w/b"
	pathF     = "/w/f"
	pathNew   = "/w/new"
	commMkdir = "mkdir"
)

func create(path string) fstrack.Change {
	return fstrack.Change{Op: fstrack.OpOpenCreate, Path: path, UID: 1000, PID: 7, Comm: "touch"}
}

func mkdir(path string) fstrack.Change {
	return fstrack.Change{Op: fstrack.OpMkdir, Path: path, UID: 1000, PID: 7, Comm: commMkdir}
}

func unlink(path string) fstrack.Change {
	return fstrack.Change{Op: fstrack.OpUnlink, Path: path, UID: 1000, PID: 7, Comm: "rm"}
}

func rmdir(path string) fstrack.Change {
	return fstrack.Change{Op: fstrack.OpRmdir, Path: path, UID: 1000, PID: 7, Comm: "rm"}
}

func rename(from, to string, existed bool) fstrack.Change {
	return fstrack.Change{Op: fstrack.OpRename, Path: from, Path2: to, Existed: existed, UID: 1000, PID: 7, Comm: "mv"}
}

func apply(changes ...fstrack.Change) fstrack.Result {
	t := fstrack.NewTree(0)
	for _, c := range changes {
		t.Apply(c)
	}
	return t.Result()
}

func createdPaths(r fstrack.Result) []string {
	out := make([]string, 0, len(r.Created))
	for _, c := range r.Created {
		out = append(out, c.Path)
	}
	return out
}

func modifiedPaths(r fstrack.Result) []string {
	out := make([]string, 0, len(r.Modified))
	for _, m := range r.Modified {
		out = append(out, m.Path)
	}
	return out
}

func check(t *testing.T, r fstrack.Result, created, modified []string) {
	t.Helper()
	if got := createdPaths(r); !slices.Equal(got, created) {
		t.Errorf("created = %q, want %q", got, created)
	}
	if got := modifiedPaths(r); !slices.Equal(got, modified) {
		t.Errorf("modified = %q, want %q", got, modified)
	}
}

func TestNewTreeIsTheTopCreatedPath(t *testing.T) {
	t.Parallel()
	r := apply(mkdir(pathA), mkdir("/w/a/b"), mkdir("/w/a/b/c"), create("/w/a/b/c/f"), create("/w/top"))
	check(t, r, []string{pathA, "/w/top"}, nil)
	if r.Total != 5 {
		t.Errorf("total = %d, want 5", r.Total)
	}
}

func TestRenameOverAnExistingFileIsModified(t *testing.T) {
	t.Parallel()
	r := apply(create("/w/.tmp1"), rename("/w/.tmp1", "/w/existing", true))
	check(t, r, nil, []string{"/w/existing"})
}

func TestRenameOfANewFileOverANewFileStaysCreated(t *testing.T) {
	t.Parallel()
	r := apply(create(pathA), create(pathB), rename(pathA, pathB, true))
	check(t, r, []string{pathB}, nil)
}

func TestRenamedNewTreeIsCreatedUnderTheNewNameOnly(t *testing.T) {
	t.Parallel()
	r := apply(mkdir("/w/x"), create("/w/x/f"), mkdir("/w/x/d"), create("/w/x/d/g"), rename("/w/x", "/w/y", false))
	check(t, r, []string{"/w/y"}, nil)
	if r.Total != 4 {
		t.Errorf("total = %d, want 4", r.Total)
	}
}

func TestCreatedThenRemovedIsNotReported(t *testing.T) {
	t.Parallel()
	r := apply(create(pathF), unlink(pathF), mkdir("/w/t"), mkdir("/w/t/u"), create("/w/t/u/f"),
		unlink("/w/t/u/f"), rmdir("/w/t/u"), rmdir("/w/t"))
	check(t, r, nil, nil)
}

func TestRemovedAndMadeAgainIsModified(t *testing.T) {
	t.Parallel()
	r := apply(unlink("/w/old"), create("/w/old"), rmdir("/w/olddir"), mkdir("/w/olddir"))
	check(t, r, nil, []string{"/w/old", "/w/olddir"})
}

func TestExchangeOfTwoExistingFilesModifiesBoth(t *testing.T) {
	t.Parallel()
	c := rename(pathA, pathB, true)
	c.Exchange = true
	check(t, apply(c), nil, []string{pathA, pathB})
}

func TestExchangeOfANewAndAnOldFile(t *testing.T) {
	t.Parallel()
	c := rename(pathNew, "/w/old", true)
	c.Exchange = true
	// The new file now has the old name; the old one has the new name.
	check(t, apply(create(pathNew), c), []string{"/w/old"}, []string{pathNew})
}

func TestMovingAForeignFileInIsCreated(t *testing.T) {
	t.Parallel()
	r := apply(rename("/elsewhere/f", pathF, false))
	check(t, r, []string{pathF}, nil)
	if r.Created[0].Op != "rename" {
		t.Errorf("op = %q, want rename", r.Created[0].Op)
	}
}

func TestLinkOverAnExistingNameIsModified(t *testing.T) {
	t.Parallel()
	r := apply(fstrack.Change{Op: fstrack.OpLink, Path: "/w/l", Existed: true, UID: 1000},
		fstrack.Change{Op: fstrack.OpLink, Path: pathNew, UID: 1000},
		fstrack.Change{Op: fstrack.OpSymlink, Path: "/w/sym", UID: 1000},
		fstrack.Change{Op: fstrack.OpMknod, Path: "/w/fifo", UID: 1000})
	check(t, r, []string{"/w/fifo", pathNew, "/w/sym"}, []string{"/w/l"})
}

func TestTopCarriesEveryCreatorUID(t *testing.T) {
	t.Parallel()
	root := create("/w/a/root-file")
	root.UID = 0
	r := apply(mkdir(pathA), root)
	if len(r.Created) != 1 {
		t.Fatalf("created = %v", r.Created)
	}
	top := r.Created[0]
	if top.UID != 1000 || !slices.Equal(top.UIDs, []uint32{0, 1000}) {
		t.Errorf("top uid %d uids %v, want 1000 and [0 1000]", top.UID, top.UIDs)
	}
}

func TestRootCreatedTopHasUIDZero(t *testing.T) {
	t.Parallel()
	c := mkdir("/w/root-dir")
	c.UID, c.Comm = 0, commMkdir
	r := apply(c)
	if len(r.Created) != 1 || r.Created[0].UID != 0 || r.Created[0].Comm != commMkdir {
		t.Errorf("created = %+v", r.Created)
	}
}

func TestRenamingAModifiedFileAwayLeavesTheOldNameRemoved(t *testing.T) {
	t.Parallel()
	// A pre-existing file moved away and a new one made in its place: the
	// new file replaces one that existed, so it is modified.
	r := apply(rename("/w/conf", "/w/conf.bak", false), create("/w/conf"))
	check(t, r, []string{"/w/conf.bak"}, []string{"/w/conf"})
}

func TestTreeStopsAddingAtItsLimit(t *testing.T) {
	t.Parallel()
	// The limit counts every name, so /w takes one.
	tr := fstrack.NewTree(4)
	for _, c := range []fstrack.Change{create("/w/1"), create("/w/2"), create("/w/3"), create("/w/4"), create("/w/5")} {
		tr.Apply(c)
	}
	r := tr.Result()
	if !r.Overflow || len(r.Created) != 3 {
		t.Errorf("overflow %v created %v, want true and 3", r.Overflow, createdPaths(r))
	}
}

func TestRelativeOrEmptyPathsAreIgnored(t *testing.T) {
	t.Parallel()
	check(t, apply(create(""), create("relative"), mkdir("/")), nil, nil)
}

func vanishedPaths(r fstrack.Result) []string {
	out := make([]string, 0, len(r.Vanished))
	for _, v := range r.Vanished {
		out = append(out, v.Path)
	}
	return out
}

// A build folder that a command makes and removes again leaves nothing in
// Created, but the watch saw the command make it: it is reported once, as
// the top-most path, so the chat's record can say it made that path.
func TestCreatedThenRemovedIsVanished(t *testing.T) {
	t.Parallel()
	r := apply(mkdir("/w/b"), mkdir("/w/b/u"), create("/w/b/u/f"), unlink("/w/b/u/f"), rmdir("/w/b/u"), rmdir("/w/b"),
		create(pathF), unlink(pathF))
	check(t, r, nil, nil)
	if got, want := vanishedPaths(r), []string{"/w/b", pathF}; !slices.Equal(got, want) {
		t.Errorf("vanished = %q, want %q", got, want)
	}
	if r.Vanished[0].UID != 1000 || r.Vanished[0].Comm != commMkdir {
		t.Errorf("vanished[0] = %+v, want uid 1000 made by %s", r.Vanished[0], commMkdir)
	}
}

func TestVanishedFolderMadeAgainIsCreatedNotVanished(t *testing.T) {
	t.Parallel()
	r := apply(mkdir("/w/b"), rmdir("/w/b"), mkdir("/w/b"), create("/w/b/f"), create("/w/c"), unlink("/w/c"))
	check(t, r, []string{"/w/b"}, nil)
	if got, want := vanishedPaths(r), []string{"/w/c"}; !slices.Equal(got, want) {
		t.Errorf("vanished = %q, want %q", got, want)
	}
}

func TestRemovingAnOldPathIsNotVanished(t *testing.T) {
	t.Parallel()
	r := apply(unlink("/w/old"), rmdir("/w/olddir"))
	if got := vanishedPaths(r); len(got) != 0 {
		t.Errorf("vanished = %q, want none: the command did not make them", got)
	}
}
