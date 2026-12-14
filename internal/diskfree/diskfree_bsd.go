//go:build unix && !linux

package diskfree

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// Available is the space at path that an unprivileged user can use, in
// bytes.
func Available(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// Sync flushes every file system's buffers to disk. It reports no error:
// the callers only make a written file durable before they go on.
func Sync() { _ = syscall.Sync() }

// Usage is the space at path that an unprivileged user can use and the
// size of the file system, in bytes.
func Usage(path string) (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return uint64(st.Bavail) * uint64(st.Bsize), uint64(st.Blocks) * uint64(st.Bsize), nil
}

// FSID names the file system that holds path: two paths with the same id
// are on the same file system.
func FSID(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return "", errors.New("stat gave no device")
	}
	return fmt.Sprintf("dev:%d", uint64(st.Dev)), nil //nolint:unconvert // Dev has different widths
}
