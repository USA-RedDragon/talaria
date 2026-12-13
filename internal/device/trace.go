package device

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/USA-RedDragon/talaria/internal/fstrack"
	"github.com/USA-RedDragon/talaria/protocol"
)

// maxTraceTops is the most created paths an exit carries.
const maxTraceTops = protocol.MaxTracedPaths

// sizeBudget bounds the time spent adding up the sizes of one command's
// created folders.
const sizeBudget = 2 * time.Second

// traceContext is what traceMessage needs to know about the device.
type traceContext struct {
	// uid is the device's user.
	uid uint32
	// roots are the folders whose direct children come first when the
	// list is cut: the home folder, ~/.cache, ~/Projects and the
	// command's folder.
	roots []string
}

// traceMessage turns the service's report into the exit's trace: the
// created tops that still exist, those in roots first, at most
// maxTraceTops of them, each with its size and whether deleting it
// needs root. It also lists the tops the command made and removed again.
func traceMessage(r *fstrack.Report, tc traceContext) *protocol.Trace {
	tr := &protocol.Trace{Mode: r.Mode, Lost: r.Lost, Incomplete: r.Incomplete, Created: []protocol.TracedPath{}}
	tops := slices.Clone(r.Created)
	inRoot := func(p string) bool { return slices.Contains(tc.roots, filepath.Dir(p)) }
	slices.SortStableFunc(tops, func(a, b fstrack.Top) int {
		switch ra, rb := inRoot(a.Path), inRoot(b.Path); {
		case ra && !rb:
			return -1
		case rb && !ra:
			return 1
		}
		return 0
	})
	deadline := time.Now().Add(sizeBudget)
	for _, top := range tops {
		fi, err := os.Lstat(top.Path)
		if err != nil {
			continue
		}
		if len(tr.Created) == maxTraceTops {
			tr.More++
			continue
		}
		p := protocol.TracedPath{Path: top.Path, Dir: fi.IsDir(), Size: fi.Size(), UID: top.UID}
		p.Sudo = slices.ContainsFunc(top.UIDs, func(u uint32) bool { return u != tc.uid }) || top.UID != tc.uid ||
			owner(fi) != tc.uid
		if fi.IsDir() && time.Now().Before(deadline) {
			p.Size = treeSize(top.Path, deadline)
		}
		tr.Created = append(tr.Created, p)
	}
	for _, v := range r.Vanished {
		if len(tr.Vanished) == maxTraceTops {
			break
		}
		if filepath.IsAbs(v.Path) {
			tr.Vanished = append(tr.Vanished, protocol.VanishedPath{Path: v.Path, UID: v.UID})
		}
	}
	return tr
}

// treeSize adds up the sizes in the folder dir until deadline.
func treeSize(dir string, deadline time.Time) int64 {
	var n int64
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // a folder that cannot be read adds nothing
		}
		if time.Now().After(deadline) {
			return filepath.SkipAll
		}
		if fi, err := d.Info(); err == nil {
			n += fi.Size()
		}
		return nil
	})
	return n
}

// traceContext is the device's user and the folders whose new children
// matter most, for a command that ran in cwd.
func (c *Client) traceContext(cwd string) traceContext {
	tc := traceContext{uid: uint32(os.Getuid())} //nolint:gosec // a uid
	if h := c.opts.Home; h != "" {
		tc.roots = append(tc.roots, h, filepath.Join(h, ".cache"), filepath.Join(h, "Projects"))
	}
	if cwd != "" && !slices.Contains(tc.roots, cwd) {
		tc.roots = append(tc.roots, cwd)
	}
	return tc
}
