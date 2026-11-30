// Package created records the files and directories that each agent command
// creates under the usual work roots, so that Hermes can list what an agent
// left behind. It watches with inotify (Linux only, no root, no fanotify):
// ~/.cache and $HOME themselves, ~/Projects and the chat's bound folder down
// to a depth limit. Each new path is reported once, as its top-most new
// directory. Paths that existed before a command are never reported.
package created

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Path is one path a command created that still exists when it ends.
// Shared is true when another command ran while it was created, so the
// device cannot tell which of them made it.
type Path struct {
	Path   string `json:"path"`
	Dir    bool   `json:"dir,omitempty"`
	Size   int64  `json:"size"`
	Shared bool   `json:"shared,omitempty"`
}

// Options tune a Tracker. Zero values take the defaults.
type Options struct {
	// Home is the user's home directory; required.
	Home string
	// MaxDepth is how many directory levels below ~/Projects and a bound
	// folder are watched.
	MaxDepth int
	// MaxWatches caps the inotify watches the tracker holds. Past it, or
	// when the kernel refuses more, deeper directories are not watched.
	MaxWatches int
	// MaxPaths caps the paths one command reports.
	MaxPaths int
}

const (
	defaultMaxDepth   = 4
	defaultMaxWatches = 32768
	defaultMaxPaths   = 200
	sizeWalkLimit     = 100000
	sizeWalkTime      = 2 * time.Second
)

// skipDir reports a directory whose insides are never watched: its own
// creation is still reported, but what tools write inside it is not.
func skipDir(name string) bool {
	switch name {
	case ".git", "node_modules", "target", ".venv", "venv", "__pycache__", ".cache", "vendor", ".tox",
		".mypy_cache", ".pytest_cache", ".ruff_cache", ".gradle", ".next", "dist", "build":
		return true
	}
	return false
}

func (o Options) withDefaults() Options {
	if o.MaxDepth <= 0 {
		o.MaxDepth = defaultMaxDepth
	}
	if o.MaxWatches <= 0 {
		o.MaxWatches = defaultMaxWatches
	}
	if o.MaxPaths <= 0 {
		o.MaxPaths = defaultMaxPaths
	}
	return o
}

// root is one watched directory and how deep below it is watched.
type root struct {
	path  string
	depth int
}

func homeRoots(home string, depth int) []root {
	return []root{
		{filepath.Join(home, ".cache"), 0},
		{home, 0},
		{filepath.Join(home, "Projects"), depth},
	}
}

// collapse keeps the top-most of paths: one whose parent directory chain
// holds another of them is dropped. The result is sorted.
func collapse(paths []string) []string {
	sorted := slices.Clone(paths)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	out := make([]string, 0, len(sorted))
	for _, p := range sorted {
		if len(out) > 0 && within(p, out[len(out)-1]) {
			continue
		}
		out = append(out, p)
	}
	return out
}

func within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}

// describe stats the collapsed paths: missing ones are dropped, a
// directory's size is the sum of the regular files in it (bounded).
func describe(paths []string, shared map[string]bool, maxPaths int) ([]Path, int) {
	out := make([]Path, 0, len(paths))
	dropped := 0
	for _, p := range paths {
		fi, err := os.Lstat(p)
		if err != nil {
			continue
		}
		if len(out) >= maxPaths {
			dropped++
			continue
		}
		e := Path{Path: p, Dir: fi.IsDir(), Size: fi.Size(), Shared: shared[p]}
		if e.Dir {
			e.Size = dirSize(p)
		}
		out = append(out, e)
	}
	return out, dropped
}

func dirSize(dir string) int64 {
	var total int64
	seen := 0
	deadline := time.Now().Add(sizeWalkTime)
	_ = filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return fs.SkipDir
		}
		seen++
		if seen > sizeWalkLimit || (seen%1024 == 0 && time.Now().After(deadline)) {
			return filepath.SkipAll
		}
		if d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				total += info.Size()
			}
		}
		return nil
	})
	return total
}
