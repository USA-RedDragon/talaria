//go:build unix

package firefoxtest_test

import (
	"context"
	"io"
	"net/http"
	"os"
	"testing"
	"time"
)

// pollPage is a page shaped like a Lightning case page that keeps talking to
// its own host: a POST every half second, the outcome of the latest one in #status.
const pollPage = `<title>poll</title><p id="status">loading</p>
<script>
setInterval(() => {
  const x = new XMLHttpRequest();
  x.open("POST", "/aura");
  x.onerror = () => { document.getElementById("status").textContent = "own host blocked"; };
  x.onload = () => { document.getElementById("status").textContent = "aura " + x.responseText; };
  x.send("message=read");
}, 500);
</script>`

// TestFirefoxHungScriptHeals is the case page of 2026-12-08: an inline
// read-only browser_eval that does not return (a long sleep in a throttled
// background tab) held the tab's limits until the tool timed out, so the
// page's own POSTs stayed cancelled and Lightning showed "Sorry to
// interrupt" for good. The script must be stopped in time, the tool must
// say so, and the page must be loaded again without the limits.
func TestFirefoxHungScriptHeals(t *testing.T) { //nolint:paralleltest // one Firefox at a time
	if os.Getenv("HERMES_BROWSER_E2E") != "1" {
		t.Skip("set HERMES_BROWSER_E2E=1 to drive a throwaway headless Firefox")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	b, _ := startFirefox(ctx, t)

	h := &hits{n: map[string]int{}}
	srv := serveOn(ctx, t, loopback, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.add(r.Method + " " + r.URL.Path)
		switch r.URL.Path {
		case "/poll":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, pollPage)
		case "/aura":
			_, _ = io.WriteString(w, "AURA-OK")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Setenv("HERMES_BROWSER_E2E_HUNG", "1")

	pluginLayer(ctx, t, b, srv.URL, srv.URL, nil, "test_hung_script_page_heals")

	if h.get("GET /poll") < 2 {
		t.Error("the page was not loaded again after the script was stopped")
	}
}
