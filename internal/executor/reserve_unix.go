//go:build unix

package executor

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
)

// A command needs a folder of its own in the spool, and a few files in it
// (spec.json, state.json, out, exit.json). On a full disk none of them can
// be made, so no command could start and none could record how it ended.
//
// The spool therefore keeps a small pool of slots: folders in
// <spool>/.reserve, each holding a file named reserve whose blocks are
// allocated (fallocate) and the empty lock and out files the holder opens.
// When the folder of a command cannot be made for want of space, a slot is
// renamed into the spool as the command's folder (a rename needs no new
// blocks). The command's first write that finds the disk full gives up the
// slot's reserve file and tries again, so spec.json, state.json, the output
// and exit.json are written from space that was set aside while the disk
// had room. Slots are made again as soon as space allows.
//
// Slots live inside the spool folder, which comes from the daemon's state
// directory (config or data); there is no other fallback folder.
const (
	reserveDir  = ".reserve"
	reserveFile = "reserve"
	slotPrefix  = "slot-"
)

// reserved is the pool of a Spool.
type reserved struct {
	mu   sync.Mutex
	want int
	size int64
}

func (sp *Spool) reservePath() string { return filepath.Join(sp.Dir, reserveDir) }

// Reserve sets the pool to n slots of size bytes and fills it now. Slots
// that cannot be made for want of space are made by later calls to TopUp.
func (sp *Spool) Reserve(n int, size int64) {
	sp.pool.mu.Lock()
	sp.pool.want, sp.pool.size = n, size
	sp.pool.mu.Unlock()
	sp.TopUp()
}

// Slots is the number of slots that hold their space now.
func (sp *Spool) Slots() int {
	n := 0
	for _, name := range sp.slotNames() {
		sp.pool.mu.Lock()
		size := sp.pool.size
		sp.pool.mu.Unlock()
		if st, err := os.Stat(filepath.Join(sp.reservePath(), name, reserveFile)); err == nil && st.Size() >= size {
			n++
		}
	}
	return n
}

func (sp *Spool) slotNames() []string {
	entries, err := os.ReadDir(sp.reservePath())
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), slotPrefix) {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// TopUp makes the slots that are missing, as far as the disk has room.
func (sp *Spool) TopUp() {
	sp.pool.mu.Lock()
	defer sp.pool.mu.Unlock()
	if sp.pool.want <= 0 {
		return
	}
	if err := os.MkdirAll(sp.reservePath(), 0o700); err != nil {
		return
	}
	have := map[string]bool{}
	for _, name := range sp.slotNames() {
		dir := filepath.Join(sp.reservePath(), name)
		if st, err := os.Stat(filepath.Join(dir, reserveFile)); err != nil || st.Size() < sp.pool.size {
			// Half made, or the reserve was given up: make it whole or drop it.
			if err := fillSlot(dir, sp.pool.size); err != nil {
				_ = os.RemoveAll(dir)
				continue
			}
		}
		have[name] = true
	}
	for i := 0; len(have) < sp.pool.want && i < sp.pool.want*4; i++ {
		name := fmt.Sprintf("%s%d", slotPrefix, i)
		if have[name] {
			continue
		}
		dir := filepath.Join(sp.reservePath(), name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			if errors.Is(err, os.ErrExist) {
				continue
			}
			return
		}
		if err := fillSlot(dir, sp.pool.size); err != nil {
			_ = os.RemoveAll(dir)
			return
		}
		have[name] = true
	}
}

// fillSlot gives dir its reserve file, allocated to size, and the empty
// files the holder opens.
func fillSlot(dir string, size int64) error {
	f, err := os.OpenFile(filepath.Join(dir, reserveFile), os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := allocate(f, size); err != nil {
		return err
	}
	for _, name := range []string{lockFile, outFile} {
		g, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE, 0o600)
		if err != nil {
			return err
		}
		_ = g.Close()
	}
	return nil
}

// makeCommandDir makes the folder of a new command: a plain mkdir, or on a
// full disk a slot renamed into place.
func (sp *Spool) makeCommandDir() (string, error) {
	dir := filepath.Join(sp.Dir, newDirName())
	err := os.Mkdir(dir, 0o700)
	if err == nil {
		// A folder can be made when its files cannot (a block-less
		// mkdir on tmpfs, a free inode but no free block elsewhere).
		if err = probeSpace(dir); err == nil {
			sp.TopUp()
			return dir, nil
		}
		_ = os.RemoveAll(dir)
	}
	if !isNoSpace(err) {
		return "", err
	}
	if serr := sp.takeSlot(dir); serr != nil {
		slog.Warn("The disk is full and no spool slot is left", "dir", sp.Dir)
		return "", err
	}
	slog.Warn("The disk is full: a command runs from a reserved spool slot", "slots_left", sp.Slots())
	return dir, nil
}

func (sp *Spool) takeSlot(dir string) error {
	sp.pool.mu.Lock()
	defer sp.pool.mu.Unlock()
	var last error = os.ErrNotExist
	for _, name := range sp.slotNames() {
		last = os.Rename(filepath.Join(sp.reservePath(), name), dir)
		if last == nil {
			return nil
		}
	}
	return last
}

// probeSpace writes and removes one file's worth of blocks in dir.
func probeSpace(dir string) error {
	p := filepath.Join(dir, "probe")
	err := os.WriteFile(p, make([]byte, 4096), 0o600)
	_ = os.Remove(p)
	return err
}

func isNoSpace(err error) bool {
	return errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT)
}

// releaseReserve gives up the reserve file of the command folder dir, so
// that the writes that failed for want of space can be tried again. It
// reports whether there was one.
func releaseReserve(dir string) bool {
	return os.Remove(filepath.Join(dir, reserveFile)) == nil
}

// writeFileSpace is os.WriteFile that, on a full disk, spends the reserve
// of the command folder it writes into and tries once more.
func writeFileSpace(path string, data []byte, perm os.FileMode) error {
	err := os.WriteFile(path, data, perm)
	if err != nil && isNoSpace(err) && releaseReserve(filepath.Dir(path)) {
		_ = os.Remove(path)
		return os.WriteFile(path, data, perm)
	}
	return err
}

// writeBlocks fills f with size bytes of zeros: on a file system without
// fallocate they are the only way to own the blocks.
func writeBlocks(f *os.File, size int64) error {
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err := f.WriteAt(make([]byte, size), 0)
	return err
}
