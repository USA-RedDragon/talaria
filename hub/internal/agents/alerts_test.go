package agents_test

import (
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/store"
)

func TestAlertTools(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	const subscribe = "alert_subscribe"
	a := e.do(subscribe, chat("s1"), map[string]string{"matchers": "{}"})
	sub, ok := a.result.(store.AlertSubscription)
	if !ok || sub.ID == "" {
		t.Fatalf("subscribe %+v", a)
	}
	for _, sid := range []string{"s1", "s2"} {
		a = e.do("alert_subscriptions", chat(sid), map[string]string{})
		list, ok := a.result.([]store.AlertSubscription)
		if !ok || (len(list) == 1) != (sid == "s1") {
			t.Fatalf("list %+v", a)
		}
	}
	for _, caller := range []string{"s2", "s1"} {
		a = e.do("alert_unsubscribe", chat(caller), map[string]string{"id": sub.ID})
		if (a.code == "") != (caller == "s1") {
			t.Fatalf("unsubscribe %+v", a)
		}
	}
	if a = e.do(subscribe, subagentCaller(), map[string]string{"matchers": "{}"}); a.code == "" {
		t.Fatal("subagent subscribed")
	}
}
