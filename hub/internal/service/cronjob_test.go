package service_test

import (
	"context"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// A scheduled run's id is local-<64 hex> and names no job; Hermes lists the
// job in the run's row (cron_job_id), and the chat list carries it.
func TestListedCronRunNamesItsJob(t *testing.T) {
	t.Parallel()
	e := setup(t, service.Options{})
	run := "local-" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	e.gw.AddSession(&gatewaytest.Session{ID: run, Title: "keepalive · Nov 30 19:40", Source: sourceCron, CronJobID: "94638be22207", StartedAt: 3000})
	e.gw.AddSession(&gatewaytest.Session{ID: "local-plain", Title: "A chat", Source: "gui", CronJobID: "ignored", StartedAt: 3001})
	ss, err := e.svc.Sessions(context.Background(), userAlice)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, s := range ss {
		got[s.ID] = s.CronJob
	}
	if got[run] != "94638be22207" || got["local-plain"] != "" {
		t.Fatalf("cron jobs of the listed chats = %v", got)
	}
}
