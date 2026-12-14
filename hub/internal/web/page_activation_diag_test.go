package web_test

import (
	"bytes"
	"fmt"
	"runtime/pprof"
	"strings"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

const (
	diagStackCap = 60 << 10
	diagHubPkg   = "talaria/hub/internal/"
)

// hubStacks is the goroutine dump of this process, cut to the goroutines
// that have a frame in the hub's own packages and to limit bytes.
func hubStacks(limit int) string {
	var buf bytes.Buffer
	if err := pprof.Lookup("goroutine").WriteTo(&buf, 2); err != nil {
		return "goroutine dump failed: " + err.Error()
	}
	return filterStacks(buf.String(), diagHubPkg, limit)
}

// filterStacks keeps the goroutine blocks of dump that mention substr, and
// at most limit bytes of them.
func filterStacks(dump, substr string, limit int) string {
	var out strings.Builder
	kept, total := 0, 0
	for _, blk := range strings.Split(dump, "\n\n") {
		if strings.TrimSpace(blk) == "" {
			continue
		}
		total++
		if !strings.Contains(blk, substr) {
			continue
		}
		if out.Len()+len(blk)+2 > limit {
			fmt.Fprintf(&out, "... cut at %d bytes\n", limit)
			break
		}
		out.WriteString(blk + "\n\n")
		kept++
	}
	return fmt.Sprintf("%d of %d goroutines mention %s\n\n%s", kept, total, substr, out.String())
}

// gatewayCalls lists what the fake gateway received, one line each, with the
// time since start it came in and, for a call that was answered, how long
// the answer took. Calls that are not about prompts or sessions' turns are
// counted, not listed, so the output stays short.
func gatewayCalls(calls []gatewaytest.Call, start time.Time) string {
	var b strings.Builder
	other := map[string]int{}
	for _, c := range calls {
		if c.Method != gateway.MethodPromptSubmit && !strings.HasPrefix(c.Method, "prompt.") {
			other[c.Method]++
			continue
		}
		ans := "UNANSWERED"
		if !c.Answered.IsZero() {
			ans = "answered after " + c.Answered.Sub(c.At).Round(time.Millisecond).String()
		}
		fmt.Fprintf(&b, "  +%v %s %s\n", c.At.Sub(start).Round(time.Millisecond), c.Method, ans)
	}
	if b.Len() == 0 {
		b.WriteString("  no prompt.* call reached the fake gateway\n")
	}
	fmt.Fprintf(&b, "  other calls: %v\n", other)
	return b.String()
}

// hubDiag is what the hub was doing when a browser driver failed: the
// fake gateway's prompt calls and the hub's goroutines.
func hubDiag(gw *gatewaytest.Gateway, start time.Time) string {
	return fmt.Sprintf("--- fake gateway calls (times since the test's start; now +%v):\n%s--- hub goroutines:\n%s",
		time.Since(start).Round(time.Millisecond), gatewayCalls(gw.Calls(), start), hubStacks(diagStackCap))
}
