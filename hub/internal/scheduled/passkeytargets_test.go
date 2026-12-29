package scheduled_test

import "testing"

func TestPasskeyJobsOnlyForComputer(t *testing.T) {
	t.Parallel()
	const scheduleField = "schedule_display"
	const here, away, foreign = "here", "away", "other"
	e := setup(t, alice, bob)
	ctx := t.Context()
	for _, id := range []string{here, away, foreign, "unbound"} {
		e.dash.Add(map[string]any{"id": id, kName: "Order updates", scheduleField: "Daily at 8 AM"})
	}
	e.choices(t, map[string]string{here: devAlice, away: devBob, foreign: devAlice}, map[string]string{here: alice, away: alice, foreign: bob, "unbound": alice})
	jobs, err := e.svc.PasskeyJobs(ctx, alice, backend, devAlice)
	if err != nil || len(jobs) != 1 || jobs[0].ID != here || jobs[0].Name != "Order updates" || jobs[0].Schedule != "Daily at 8 AM" || jobs[0].Kind != "job" {
		t.Fatal("wrong job selection", err)
	}
	if err := e.svc.DeleteJob(ctx, alice, backend, here); err != nil {
		t.Fatal(err)
	}
	if jobs, err = e.svc.PasskeyJobs(ctx, alice, backend, devAlice); err != nil || len(jobs) != 0 {
		t.Fatal("deleted job remains eligible", err)
	}
	if _, err = e.svc.PasskeyJobs(ctx, carol, backend, devAlice); err == nil {
		t.Fatal("unauthorized backend")
	}
}
