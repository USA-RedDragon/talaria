package fstrack

import (
	"slices"
	"strings"
)

// DefaultTreeLimit is how many paths one watch keeps at most.
const DefaultTreeLimit = 1 << 18

// Change is one confirmed file system operation of a watched process.
type Change struct {
	Op Op
	// Path is the operation's path; for a rename the source, and Path2
	// the target.
	Path, Path2 string
	// Existed is true when the target name existed before (rename, link).
	Existed bool
	// Exchange is a rename that swapped two existing names.
	Exchange bool
	UID, PID uint32
	Comm     string
	Cgroup   uint64
}

// Top is a created path that no other created path holds: a new folder
// stands for everything made inside it.
type Top struct {
	Path string `json:"path"`
	UID  uint32 `json:"uid"`
	PID  uint32 `json:"pid"`
	Comm string `json:"comm"`
	Op   string `json:"op"`
	// UIDs are the users that created the path or anything inside it.
	UIDs []uint32 `json:"uids"`
}

// Modified is a path that existed before and that a watched process
// replaced or made again.
type Modified struct {
	Path string `json:"path"`
	UID  uint32 `json:"uid"`
	PID  uint32 `json:"pid"`
	Comm string `json:"comm"`
	Op   string `json:"op"`
}

// Result is what a watch found.
type Result struct {
	Created  []Top      `json:"created"`
	Modified []Modified `json:"modified"`
	// Vanished are the top-most paths that a watched process made and
	// that a watched process removed again before the watch ended, such
	// as a build folder the command deletes at its end. They are gone:
	// Created never holds them. Only the evidence that the command made
	// them remains.
	Vanished []Top `json:"vanished,omitempty"`
	// Total counts every created path, nested ones too.
	Total int `json:"total"`
	// Overflow is true when the watch reached its limit of paths and
	// stopped adding new ones.
	Overflow bool `json:"overflow,omitempty"`
}

type state uint8

const (
	// stNone is a name on the way to other paths.
	stNone state = iota
	// stCreated did not exist before and a watched process made it.
	stCreated
	// stModified existed before and a watched process replaced it.
	stModified
	// stGone existed before and a watched process removed it, so a path
	// made there later replaces it.
	stGone
)

type node struct {
	parent   *node
	name     string
	children map[string]*node
	state    state
	uid, pid uint32
	comm     string
	op       Op
}

// Tree is the net effect of one watch's changes: which paths are new,
// which replaced a path that existed, and which existing paths are gone.
type Tree struct {
	root     node
	nodes    int
	limit    int
	overflow bool
	// vanished are the paths made and removed again, by path.
	vanished map[string]Top
}

// NewTree returns an empty tree that holds at most limit paths, or
// DefaultTreeLimit for 0.
func NewTree(limit int) *Tree {
	if limit <= 0 {
		limit = DefaultTreeLimit
	}
	return &Tree{limit: limit}
}

func split(path string) ([]string, bool) {
	if len(path) < 2 || path[0] != '/' {
		return nil, false
	}
	parts := strings.Split(path[1:], "/")
	if slices.Contains(parts, "") {
		return nil, false
	}
	return parts, true
}

// find returns the node of path, making the missing names when create is
// true. It returns nil for an invalid path, a missing path, or when the
// tree is full.
func (t *Tree) find(path string, create bool) *node {
	parts, ok := split(path)
	if !ok {
		return nil
	}
	n := &t.root
	for _, p := range parts {
		c := n.children[p]
		if c == nil {
			if !create {
				return nil
			}
			if t.nodes >= t.limit {
				t.overflow = true
				return nil
			}
			if n.children == nil {
				n.children = map[string]*node{}
			}
			c = &node{parent: n, name: p}
			n.children[p] = c
			t.nodes++
		}
		n = c
	}
	return n
}

func (t *Tree) count(n *node) int {
	k := 1
	for _, c := range n.children {
		k += t.count(c)
	}
	return k
}

// detach takes the node of path out of the tree.
func (t *Tree) detach(path string) *node {
	n := t.find(path, false)
	if n == nil {
		return nil
	}
	delete(n.parent.children, n.name)
	t.nodes -= t.count(n)
	t.prune(n.parent)
	n.parent = nil
	return n
}

// attach puts n at path, in place of what was there. It returns false
// when path is invalid or the tree is full.
func (t *Tree) attach(path string, n *node) bool {
	parts, ok := split(path)
	if !ok {
		return false
	}
	dir := &t.root
	if len(parts) > 1 {
		dir = t.find("/"+strings.Join(parts[:len(parts)-1], "/"), true)
		if dir == nil {
			return false
		}
	}
	name := parts[len(parts)-1]
	if old := dir.children[name]; old != nil {
		t.nodes -= t.count(old)
	}
	if dir.children == nil {
		dir.children = map[string]*node{}
	}
	n.parent, n.name = dir, name
	dir.children[name] = n
	t.nodes += t.count(n)
	return true
}

// prune removes n and its parents while they hold nothing.
func (t *Tree) prune(n *node) {
	for n != nil && n != &t.root && n.state == stNone && len(n.children) == 0 {
		p := n.parent
		delete(p.children, n.name)
		t.nodes--
		n = p
	}
}

func (n *node) set(s state, c Change) {
	n.state, n.uid, n.pid, n.comm, n.op = s, c.UID, c.PID, c.Comm, c.Op
}

// Apply adds one change.
func (t *Tree) Apply(c Change) {
	switch c.Op {
	case OpOpenCreate, OpMkdir, OpMknod, OpSymlink, OpLink:
		t.made(c)
	case OpUnlink, OpRmdir:
		t.removed(c)
	case OpRename:
		if c.Exchange {
			t.exchange(c)
		} else {
			t.rename(c)
		}
	}
}

func (t *Tree) made(c Change) {
	n := t.find(c.Path, true)
	if n == nil {
		return
	}
	switch n.state {
	case stCreated, stModified:
	case stGone:
		n.set(stModified, c)
	case stNone:
		if c.Existed {
			n.set(stModified, c)
		} else {
			n.set(stCreated, c)
		}
	}
}

func (t *Tree) removed(c Change) {
	n := t.find(c.Path, true)
	if n == nil {
		return
	}
	if n.state == stCreated {
		t.vanish(c.Path, n)
		t.nodes -= t.count(n) - 1
		n.children = nil
		n.state = stNone
		t.prune(n)
		return
	}
	t.nodes -= t.count(n) - 1
	n.children = nil
	n.set(stGone, c)
}

// vanish remembers that a watched process made path, n, and that it is
// being removed. It keeps at most limit paths.
func (t *Tree) vanish(path string, n *node) {
	if _, ok := t.vanished[path]; !ok && len(t.vanished) >= t.limit {
		t.overflow = true
		return
	}
	if t.vanished == nil {
		t.vanished = map[string]Top{}
	}
	t.vanished[path] = Top{Path: path, UID: n.uid, PID: n.pid, Comm: n.comm, Op: n.op.String(), UIDs: []uint32{n.uid}}
}

// madeHere is true when path, or a folder holding it, is a created path
// of the tree.
func (t *Tree) madeHere(path string) bool {
	parts, ok := split(path)
	if !ok {
		return false
	}
	n := &t.root
	for _, p := range parts {
		if n = n.children[p]; n == nil {
			return false
		}
		if n.state == stCreated {
			return true
		}
	}
	return false
}

func (t *Tree) rename(c Change) {
	if _, ok := split(c.Path2); !ok {
		return
	}
	src := t.detach(c.Path)
	dst := t.find(c.Path2, false)
	var kind state
	switch {
	case dst != nil && dst.state == stCreated:
		kind = stCreated
	case c.Existed || dst != nil && (dst.state == stGone || dst.state == stModified):
		kind = stModified
	default:
		kind = stCreated
	}
	moved := src
	if moved == nil {
		moved = &node{}
	}
	if kind == stModified || moved.state != stCreated {
		moved.set(kind, c)
	}
	if !t.attach(c.Path2, moved) {
		t.overflow = true
	}
	if src == nil || src.state != stCreated {
		if n := t.find(c.Path, true); n != nil {
			n.set(stGone, c)
		}
	}
}

func (t *Tree) exchange(c Change) {
	if _, ok := split(c.Path2); !ok {
		return
	}
	a, b := t.detach(c.Path), t.detach(c.Path2)
	for _, x := range []struct {
		n    *node
		path string
	}{{b, c.Path}, {a, c.Path2}} {
		n := x.n
		if n == nil {
			n = &node{}
		}
		if n.state != stCreated {
			n.set(stModified, c)
		}
		if !t.attach(x.path, n) {
			t.overflow = true
		}
	}
}

// Result returns the created tops and the modified paths, sorted by path.
func (t *Tree) Result() Result {
	r := Result{Overflow: t.overflow}
	var walk func(n *node, path string)
	walk = func(n *node, path string) {
		switch n.state {
		case stCreated:
			uids := map[uint32]bool{}
			r.Total += created(n, uids)
			top := Top{Path: path, UID: n.uid, PID: n.pid, Comm: n.comm, Op: n.op.String()}
			for u := range uids {
				top.UIDs = append(top.UIDs, u)
			}
			slices.Sort(top.UIDs)
			r.Created = append(r.Created, top)
			return
		case stModified:
			r.Modified = append(r.Modified, Modified{Path: path, UID: n.uid, PID: n.pid, Comm: n.comm, Op: n.op.String()})
		case stNone, stGone:
		}
		names := make([]string, 0, len(n.children))
		for name := range n.children {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			walk(n.children[name], path+"/"+name)
		}
	}
	walk(&t.root, "")
	r.Vanished = t.vanishedTops()
	return r
}

// created counts the created nodes in n and adds their users to uids.
func created(n *node, uids map[uint32]bool) int {
	k := 0
	if n.state == stCreated {
		k = 1
		uids[n.uid] = true
	}
	for _, c := range n.children {
		k += created(c, uids)
	}
	return k
}

// vanishedTops are the top-most vanished paths, sorted by path, without
// those a created path of the tree holds or replaced.
func (t *Tree) vanishedTops() []Top {
	paths := make([]string, 0, len(t.vanished))
	for p := range t.vanished {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	var out []Top
	for _, p := range paths {
		if t.madeHere(p) || t.insideVanished(p) {
			continue
		}
		out = append(out, t.vanished[p])
	}
	return out
}

func (t *Tree) insideVanished(path string) bool {
	for i := len(path) - 1; i > 0; i-- {
		if path[i] == '/' {
			if _, ok := t.vanished[path[:i]]; ok {
				return true
			}
		}
	}
	return false
}
