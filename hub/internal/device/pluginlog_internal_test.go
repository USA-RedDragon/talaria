package device

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

const levelWarn = "level=WARN"

// A plugin call that ended because the caller went away (a browser left the
// page) is not the plugin's fault: it logs at Debug. Any other failure of the
// plugin still warns.
func TestPluginErrorLevel(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"caller left":  {fmt.Errorf("%w: GET /devices: %w", ErrUnavailable, context.Canceled), "level=DEBUG"},
		"timed out":    {fmt.Errorf("%w: GET /devices: %w", ErrUnavailable, context.DeadlineExceeded), levelWarn},
		"refused conn": {fmt.Errorf("%w: connection refused", ErrUnavailable), levelWarn},
		"plain":        {errors.New("boom"), levelWarn},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			s := &Server{log: slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))}
			s.logPluginError(t.Context(), "list connected devices", "jacob", tc.err)
			if !strings.Contains(buf.String(), tc.want) {
				t.Fatalf("log = %q, want %s", buf.String(), tc.want)
			}
		})
	}
}
