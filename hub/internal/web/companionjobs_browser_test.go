package web_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/scheduled"
	"github.com/USA-RedDragon/talaria/hub/internal/scheduled/scheduledtest"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

// The Scheduled page shows the user's own jobs and none of the Companion's three (CMP_SHOTS, when
// set to a folder, saves screenshots at 390 and 1280 px, light and dark).
func TestScheduledPageHidesTheCompanionsJobsChrome(t *testing.T) {
	t.Parallel()
	bin := chromePath(t)
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	var e *hubEnv
	var lk sync.RWMutex
	setupInto(&e, &lk, setupWith, t, func(cfg *config.Config, opts *web.Options, _ *store.Store) {
		d := gateway.NewDialer(gateway.Credentials{BaseURL: cfg.Backends[0].URL, Provider: providerBasic, Username: clientID, Password: "pw"})
		opts.Scheduled = scheduled.New(scheduled.Options{Access: lateAccess{&e, &lk}, Backends: cfg.Backends,
			Requesters: map[string]scheduled.Requester{"pc": d}})
	})
	dash := scheduledtest.New(e.gw)
	dash.Add(map[string]any{"id": "j1", fieldName: "Chapter watch", jobSchedule: schedEvery3h})
	dash.Add(map[string]any{"id": "j2", fieldName: "Weekly backup check", jobSchedule: "every Monday at 9:00 AM"})
	for _, role := range []string{"check", "digest", "discovery"} {
		dash.Add(map[string]any{"id": "c-" + role, fieldName: "companion-" + role, jobSchedule: "every 2 hours",
			"managed_by": cmpID, "managed_role": role})
	}
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "companionjobs", "run.js"), bin, e.url, t.TempDir())
	if shots := os.Getenv("CMP_SHOTS"); shots != "" {
		cmd.Env = append(os.Environ(), "CMP_SHOTS="+shots)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
