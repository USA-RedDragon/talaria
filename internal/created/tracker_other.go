//go:build !linux

package created

// Tracker records nothing on this platform.
type Tracker struct{}

// New returns nil: created files are tracked only on Linux.
func New(Options) *Tracker { return nil }

// Start does nothing.
func (t *Tracker) Start() {}

// Begin does nothing.
func (t *Tracker) Begin(string, []string) {}

// End reports nothing.
func (t *Tracker) End(string) ([]Path, int) { return nil, 0 }

// Close does nothing.
func (t *Tracker) Close() {}
