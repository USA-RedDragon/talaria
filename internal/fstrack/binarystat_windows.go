package fstrack

import (
	"os"

	"golang.org/x/sys/windows"
)

// os.SameFile on path-based Stat results opens the path again without
// FILE_SHARE_DELETE. That can block the very rename we are watching for.
// Stat the shared handle instead: it captures the file ID immediately.
func statBinary(path string) (os.FileInfo, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	const share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(name, 0, share, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(h), path)
	defer file.Close()
	return file.Stat()
}
