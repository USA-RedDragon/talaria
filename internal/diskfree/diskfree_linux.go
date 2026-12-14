package diskfree

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

var errBlockSize = errors.New("statfs gave no block size")

// Available is the space at path that an unprivileged user can use, in
// bytes.
func Available(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, err
	}
	if st.Bsize <= 0 {
		return 0, errBlockSize
	}
	return st.Bavail * uint64(st.Bsize), nil
}

// Sync flushes every file system's buffers to disk.
func Sync() { syscall.Sync() }

// Usage is the space at path that an unprivileged user can use and the
// size of the file system, in bytes.
func Usage(path string) (free, total uint64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	if st.Bsize <= 0 {
		return 0, 0, errBlockSize
	}
	bs := uint64(st.Bsize)
	return st.Bavail * bs, st.Blocks * bs, nil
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
		return "", errBlockSize
	}
	return fmt.Sprintf("dev:%d", uint64(st.Dev)), nil //nolint:unconvert // Dev is int32 on some Unix systems
}
