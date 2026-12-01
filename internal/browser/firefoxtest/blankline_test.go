//go:build unix

package firefoxtest_test

import (
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
)

// gmailPage has editors whose DOM is like Gmail's message body: a root div
// that holds one div per line, an empty line being <div><br></div>. The
// page reports each editor's block lines (one entry per child) and its
// HTML. The doubling editor puts a second empty line after every empty
// line, as a page that breaks lines twice would.
const gmailPage = `<title>gmail</title>
<div id="g" contenteditable="true" role="textbox" aria-label="Gmail body" style="min-height:40px;border:1px solid"><div dir="ltr"><br></div></div>
<pre id="gout">lines[]</pre>
<pre id="ghtml">html[]</pre>
<pre id="gtext">text[]</pre>
<div id="d" contenteditable="true" role="textbox" aria-label="Doubling body" style="min-height:40px;border:1px solid"><div dir="ltr"><br></div></div>
<pre id="dout">dlines[]</pre>
<script>
const g = document.getElementById("g");
const d = document.getElementById("d");
function lines(el) {
  return JSON.stringify([...el.childNodes].map((n) => n.textContent));
}
function show() {
  document.getElementById("gout").textContent = "lines" + lines(g);
  document.getElementById("ghtml").textContent = "html[" + g.innerHTML + "]";
  document.getElementById("gtext").textContent = "text" + JSON.stringify([g.innerText]);
  document.getElementById("dout").textContent = "dlines" + lines(d);
}
new MutationObserver(show).observe(g, { childList: true, characterData: true, subtree: true });
new MutationObserver(show).observe(d, { childList: true, characterData: true, subtree: true });
d.addEventListener("input", () => {
  setTimeout(() => {
    for (const e of [...d.children]) {
      if (e.innerHTML === "<br>" && !e.dataset.twin) {
        const twin = e.cloneNode(true);
        twin.dataset.twin = "1";
        e.dataset.twin = "1";
        e.after(twin);
      }
    }
  }, 50);
});
show();
</script>`

// TestFirefoxBlankLines types text with blank lines into an editor with
// Gmail's DOM: N newlines must make exactly N line breaks, and the exact
// check must count blank lines.
func TestFirefoxBlankLines(t *testing.T) { //nolint:paralleltest // one Firefox at a time
	if os.Getenv("HERMES_BROWSER_E2E") != "1" {
		t.Skip("set HERMES_BROWSER_E2E=1 to drive a throwaway headless Firefox")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	b, _ := startFirefox(ctx, t)
	page := serveOn(ctx, t, loopback, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path != "/gmail" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, gmailPage)
	}))
	var tab tabResult
	call(ctx, t, b, "tab_open", map[string]any{keyURL: page.URL + "/gmail",
		keyGuard: map[string]any{keyVisit: []string{loopback}}}, &tab)
	var snap snapResult
	call(ctx, t, b, "snapshot", map[string]any{keyTab: tab.TabID}, &snap)
	body, doubling := refByName(snap.Snapshot, `"Gmail body"`), refByName(snap.Snapshot, `"Doubling body"`)
	if body == "" || doubling == "" {
		t.Fatalf("snapshot lacks the editors:\n%s", snap.Snapshot)
	}
	cases := []struct{ name, text, lines string }{
		{"one line", "A", `lines["A"]`},
		{"two lines", "A\nB", `lines["A","B"]`},
		{"one blank line", "A\n\nB", `lines["A","","B"]`},
		{"two blank lines", "A\n\n\nB", `lines["A","","","B"]`},
		{"trailing newline", "A\n", `lines["A",""]`},
		{"trailing blank line", "A\n\n", `lines["A","",""]`},
		{"leading blank line", "\nA", `lines["","A"]`},
		{"blank lines around a bullet", "Hi:\n\n- one\n- two\n\nBye", `lines["Hi:","","- one","- two","","Bye"]`},
	}
	for _, c := range cases {
		var res map[string]any
		call(ctx, t, b, "type", map[string]any{keyTab: tab.TabID, keyRef: body, keyText: c.text}, &res)
		got := gmailLines(ctx, t, b, tab.TabID, "lines")
		html := gmailLines(ctx, t, b, tab.TabID, "html[")
		t.Logf("innerText %s", gmailLines(ctx, t, b, tab.TabID, "text"))
		t.Logf("%s: %q -> %s %s result %v", c.name, c.text, got, html, res)
		if got != c.lines {
			t.Errorf("%s: the editor holds %s, want %s (%s)", c.name, got, c.lines, html)
		}
		if res["exact"] != true {
			t.Errorf("%s: exact = %v, want true", c.name, res["exact"])
		}
	}

	// A page that doubles each blank line: the text is not what was typed,
	// and the exact check must say so.
	var res map[string]any
	call(ctx, t, b, "type", map[string]any{keyTab: tab.TabID, keyRef: doubling, keyText: "A\n\nB"}, &res)
	t.Logf("type into the doubling editor: %v", res)
	if res["exact"] != false {
		t.Errorf("a doubled blank line was reported exact: %v", res)
	}
	if m, _ := res["mismatch"].(string); !strings.Contains(m, "blank") {
		t.Errorf("the mismatch does not name the blank lines: %q", m)
	}
}

// gmailLines reads the page's report that starts with prefix, a line of
// its text, after the page has settled.
func gmailLines(ctx context.Context, t *testing.T, b *broker.Broker, tabID int, prefix string) string {
	t.Helper()
	time.Sleep(300 * time.Millisecond)
	var text textResult
	call(ctx, t, b, "read_text", map[string]any{keyTab: tabID}, &text)
	for _, l := range strings.Split(text.Text, "\n") {
		if strings.HasPrefix(l, prefix) {
			return l
		}
	}
	return ""
}
