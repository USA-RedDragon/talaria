package fstrack

import (
	"errors"
	"strconv"
	"syscall"
)

// IsPseudoMagic says whether a statfs f_type is a kernel file system that
// holds no file anyone made or can remove (linux/magic.h): proc, sysfs,
// devpts, debugfs, tracefs, cgroup, cgroup2, securityfs, mqueue, pstore,
// bpf, configfs, fusectl, binfmt_misc, nsfs. A watch never reports them.
func IsPseudoMagic(magic int64) bool {
	switch magic {
	case 0x9fa0, 0x62656572, 0x1cd1, 0x64626720, 0x74726163, 0x27e0eb, 0x63677270, 0x73636673,
		0x19800202, 0x6165676c, 0xcafe4a11, 0x62656570, 0x65735543, 0x42494e4d, 0x6e736673:
		return true
	}
	return false
}

// fsMagic is the file system type under path as the process pid sees it
// (/proc/<pid>/root/<path>: a chroot, a container or a sandbox has its own
// root, and the programs report paths from it), or, when that process is
// gone, as the service sees it. ok is false when neither can be told.
func fsMagic(pid uint32, path string) (int64, bool) {
	var st syscall.Statfs_t
	err := syscall.Statfs("/proc/"+strconv.FormatUint(uint64(pid), 10)+"/root"+path, &st)
	if err != nil {
		if !errors.Is(err, syscall.ENOENT) && !errors.Is(err, syscall.ESRCH) {
			return 0, false
		}
		if err = syscall.Statfs(path, &st); err != nil {
			return 0, false
		}
	}
	return int64(st.Type), true //nolint:gosec,unconvert // f_type is a small magic number, 32 bits on some arches
}
