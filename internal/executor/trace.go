package executor

import (
	"context"

	"github.com/USA-RedDragon/talaria/internal/fstrack"
)

// Tracer registers a command's cgroup with the file tracking service
// before the command runs, and ends the watch when it has ended
// (fstrack.Tracer).
type Tracer interface {
	// Watch registers the cgroup at path, as in /proc/<pid>/cgroup.
	Watch(ctx context.Context, cgroup string) (string, error)
	// Finish ends the watch id and returns what it found.
	Finish(ctx context.Context, id string) (*fstrack.Report, error)
}
