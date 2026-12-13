package web_test

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/scheduled"
	"github.com/USA-RedDragon/talaria/hub/internal/scheduled/scheduledtest"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
)

// The runs of one scheduled job share one row in Recent, with the count of
// runs not opened and the recent runs under a chevron; a failed run keeps
// its own row. testdata/jobrowsui/run.js drives the real page: Chrome on a
// Pixel-sized phone and Firefox on a desktop. JOBROWS_SHOTS, when set to a
// folder, makes the Chrome run save screenshots there.
func TestJobRunsOneRowChrome(t *testing.T) {
	t.Parallel()
	jobRows(t, chromePath(t))
}

func TestJobRunsOneRowFirefox(t *testing.T) {
	t.Parallel()
	jobRows(t, firefoxPath(t))
}

const (
	jobWatch  = "Chapter watch"
	jobDigest = "Morning digest"
	jobLong   = "Overnight chapter watch for the serial"

	jobSchedule = "schedule_display"
	jobSource   = "source"
	jobCron     = "cron"
)

func jobRows(t *testing.T, bin string) {
	t.Helper()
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
	dash.Add(map[string]any{"id": "j1", fieldName: jobWatch, jobSchedule: schedEvery3h})
	dash.Add(map[string]any{"id": "j2", fieldName: jobDigest, jobSchedule: "every day at 9:00 AM", "last_status": "error", "last_error": "no network"})
	dash.Add(map[string]any{"id": "j3", fieldName: jobLong, jobSchedule: "every hour"})
	now := time.Now()
	run := func(id string, ago time.Duration) map[string]any {
		at := float64(now.Add(-ago).Unix())
		return map[string]any{"id": id, jobSource: jobCron, "started_at": at, "ended_at": at + 60, kTitle: jobWatch}
	}
	dash.Runs["j1"] = []map[string]any{run("r4", 1*time.Hour), run("r3", 4*time.Hour), run("r2", 7*time.Hour), run("r1", 10*time.Hour)}
	dash.Runs["j2"] = []map[string]any{run("d2", 2*time.Hour), run("d1", 26*time.Hour)}
	// A long name with a two-digit count of new runs.
	var longIDs []string
	olderIDs := make([]string, 0, 6)
	for i := 1; i <= 12; i++ {
		id := fmt.Sprintf("L%02d", i)
		ago := time.Duration(i) * 20 * time.Minute
		at := float64(now.Add(-ago).Unix())
		dash.Runs["j3"] = append(dash.Runs["j3"], map[string]any{"id": id, jobSource: jobCron, "started_at": at, "ended_at": at + 60, kTitle: jobLong})
		e.gw.AddSession(&gatewaytest.Session{ID: id, Title: jobLong, Live: true, Source: jobCron, StartedAt: at,
			Messages: []map[string]any{{kRole: roleUser, kText: "go"}, {kRole: roleAssistant, kText: "done " + id}}})
		longIDs = append(longIDs, id)
	}
	for id, ago := range map[string]time.Duration{"r1": 10 * time.Hour, "r2": 7 * time.Hour, "r3": 4 * time.Hour, "r4": time.Hour, "d1": 26 * time.Hour, "d2": 2 * time.Hour} {
		title := jobWatch
		if id[0] == 'd' {
			title = jobDigest
		}
		e.gw.AddSession(&gatewaytest.Session{ID: id, Title: title, Live: true, Source: jobCron,
			StartedAt: float64(now.Add(-ago).Unix()),
			Messages:  []map[string]any{{kRole: roleUser, kText: "go"}, {kRole: roleAssistant, kText: "done " + id}}})
	}
	// Runs older than the job lists, in the real shape: a local-<64 hex> id
	// that names nothing, source cron, the job in the run's list row.
	for i := range 6 {
		id := fmt.Sprintf("local-%02d%s", i, strings.Repeat("ab", 31))
		e.gw.AddSession(&gatewaytest.Session{ID: id, Title: jobWatch, Live: true, Source: jobCron, CronJobID: "j1",
			StartedAt: float64(now.Add(-time.Duration(20+i) * time.Hour).Unix()),
			Messages:  []map[string]any{{kRole: roleUser, kText: "go"}, {kRole: roleAssistant, kText: qDone}}})
		olderIDs = append(olderIDs, id)
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "plain", Title: "Plain chat", Live: true, StartedAt: float64(now.Add(-2 * time.Hour).Unix()),
		Messages: []map[string]any{{kRole: roleUser, kText: "hi"}, {kRole: roleAssistant, kText: textHiThere}}})
	// None of the run chats has been opened.

	api := client(t)
	m := login(t, e, api)
	for _, id := range append(append([]string{"r1", "r2", "r3", "r4", "d1", "d2"}, longIDs...), olderIDs...) {
		if s := apiJSON(t, api, http.MethodPost, e.url+"/api/sessions/pc/"+id+"/read", m.CSRF, map[string]bool{"unread": true}, nil); s != http.StatusNoContent {
			t.Fatalf("mark %s unread = %d", id, s)
		}
	}
	prof := t.TempDir()
	args := []string{filepath.Join("testdata", "jobrowsui", "run.js"), bin, e.url, prof, strings.Join(olderIDs, ",")}
	cmd := browserCmd(t.Context(), t, node, args...)
	if shots := os.Getenv("JOBROWS_SHOTS"); shots != "" {
		cmd.Env = append(os.Environ(), "JOBROWS_SHOTS="+shots)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
