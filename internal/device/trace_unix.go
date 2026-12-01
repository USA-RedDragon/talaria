//go:build unix

package device

import (
	"io/fs"
	"syscall"
)

// owner is the user that owns the file fi describes.
func owner(fi fs.FileInfo) uint32 {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Uid
	}
	return 0
}
