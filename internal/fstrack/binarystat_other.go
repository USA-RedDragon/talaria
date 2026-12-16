//go:build !windows

package fstrack

import "os"

func statBinary(path string) (os.FileInfo, error) { return os.Stat(path) }
