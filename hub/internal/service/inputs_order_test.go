package service_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/service"
)

// The inputs a chat holds are listed in the order Hermes admitted them,
// not in the order of their random admission IDs.
func TestPendingInputsListInTheOrderTheyWereSent(t *testing.T) {
	t.Parallel()
	for range 20 { // random IDs: one run could sort right by luck
		e := setup(t, service.Options{})
		running(t, e)
		ctx := context.Background()
		for i := range 6 {
			if _, err := e.svc.Prompt(ctx, userAlice, backendPC, sLive, fmt.Sprintf("queued %d", i)); err != nil {
				t.Fatal(err)
			}
		}
		sess, _ := e.gw.Session(sLive)
		want := make([]string, 0, len(sess.Pending))
		for _, p := range sess.Pending {
			want = append(want, p.AdmissionID)
		}
		got, err := e.svc.PendingInputs(ctx, userAlice, backendPC, sLive)
		if err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(got))
		for _, in := range got {
			ids = append(ids, in.ID)
		}
		if len(want) != 6 || fmt.Sprint(ids) != fmt.Sprint(want) {
			t.Fatalf("inputs listed as %v, want the order Hermes admitted them %v", ids, want)
		}
	}
}
