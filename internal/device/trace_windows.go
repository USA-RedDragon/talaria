package device

import "io/fs"

// owner is 0: Windows devices are not traced.
func owner(fs.FileInfo) uint32 { return 0 }
