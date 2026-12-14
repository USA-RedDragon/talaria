package device

import (
	"context"
	"log/slog"
	"time"

	"github.com/USA-RedDragon/talaria/internal/diskfree"
	"github.com/USA-RedDragon/talaria/protocol"
)

// DiskStat is what the device knows of the file system that holds one
// path.
type DiskStat struct {
	// Free is the space the device's user can use, Total the size, both in
	// bytes.
	Free, Total uint64
	// FS names the file system: paths with the same FS share it.
	FS string
}

// diskStat measures path with diskfree.
func diskStat(path string) (DiskStat, error) {
	free, total, err := diskfree.Usage(path)
	if err != nil {
		return DiskStat{}, err
	}
	fs, err := diskfree.FSID(path)
	if err != nil {
		return DiskStat{}, err
	}
	return DiskStat{Free: free, Total: total, FS: fs}, nil
}

// diskPaths are the paths whose file systems the device reports on: the
// user's home, the command spool and the allowed roots (the chat folders).
func diskPaths(o Options) []string {
	var paths []string
	if o.Home != "" {
		paths = append(paths, o.Home)
	}
	if o.Spool != nil && o.Spool.Dir != "" {
		paths = append(paths, o.Spool.Dir)
	}
	if o.Allow != nil {
		paths = append(paths, o.Allow.Roots()...)
	}
	return paths
}

// worstDisk measures each of paths and returns the report of the file
// system with the lowest share of free space. A file system counts once,
// at the first of its paths; a path that cannot be measured, or has a file
// system of no size, is skipped. ok is false when nothing could be measured.
func worstDisk(paths []string, stat func(string) (DiskStat, error)) (protocol.DiskFree, bool) {
	var worst protocol.DiskFree
	seen := map[string]bool{}
	ok := false
	for _, p := range paths {
		st, err := stat(p)
		if err != nil || st.Total == 0 || seen[st.FS] {
			continue
		}
		seen[st.FS] = true
		// free/total < worst.Free/worst.Total, without division.
		if ok && float64(st.Free)*float64(worst.Total) >= float64(worst.Free)*float64(st.Total) {
			continue
		}
		worst, ok = protocol.DiskFree{Type: protocol.TypeDisk, Path: p, Free: st.Free, Total: st.Total}, true
	}
	return worst, ok
}

// sendDisk writes one disk report, when there is anything to report.
func (s *session) sendDisk(ctx context.Context) {
	stat := s.c.opts.DiskStat
	if stat == nil {
		stat = diskStat
	}
	d, ok := worstDisk(diskPaths(s.c.opts), stat)
	if !ok {
		return
	}
	if err := s.send(ctx, d); err != nil && ctx.Err() == nil {
		slog.Debug("Could not send the disk report", "error", err)
	}
}

// diskReports sends the disk report right away and then every ping
// interval, so the hub can warn before the disk is full.
func (s *session) diskReports(ctx context.Context) {
	s.sendDisk(ctx)
	t := time.NewTicker(s.c.opts.PingInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.sendDisk(ctx)
		}
	}
}
