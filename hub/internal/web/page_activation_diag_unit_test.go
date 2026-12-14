package web_test

import (
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

func TestFilterStacks(t *testing.T) {
	t.Parallel()
	dump := "goroutine 1 [running]:\nmain.x()\n\ngoroutine 2 [select]:\ntalaria/hub/internal/web.a()\n\ngoroutine 3 [select]:\ntalaria/hub/internal/web.b()\n"
	got := filterStacks(dump, diagHubPkg, 1<<20)
	if !strings.HasPrefix(got, "2 of 3 goroutines") || strings.Contains(got, "main.x") || !strings.Contains(got, "web.b") {
		t.Fatalf("filter: %q", got)
	}
	got = filterStacks(dump, diagHubPkg, 60)
	if !strings.Contains(got, "1 of 3") || !strings.Contains(got, "cut at 60 bytes") || strings.Contains(got, "web.b") {
		t.Fatalf("cap: %q", got)
	}
	if !strings.Contains(hubStacks(diagStackCap), "goroutines mention") {
		t.Fatal("no live dump")
	}
}

func TestGatewayCalls(t *testing.T) {
	t.Parallel()
	t0 := time.Now()
	got := gatewayCalls([]gatewaytest.Call{
		{Method: "session.list", At: t0},
		{Method: "prompt.submit", At: t0.Add(time.Second), Answered: t0.Add(3 * time.Second)},
		{Method: "prompt.submit", At: t0.Add(4 * time.Second)},
	}, t0)
	for _, w := range []string{"+1s prompt.submit answered after 2s", "+4s prompt.submit UNANSWERED", "session.list:1"} {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in %s", w, got)
		}
	}
	if !strings.Contains(gatewayCalls(nil, t0), "no prompt.* call") {
		t.Error("empty case")
	}
}
