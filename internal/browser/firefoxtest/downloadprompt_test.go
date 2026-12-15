//go:build unix

package firefoxtest_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/bidi"
)

const dlBody = "download prompt body 456"

// dlPage has every way a page can start a download of an attachment:
// a link, a button that navigates, and buttons that click a detached anchor
// with the download attribute (a blob URL, and an HTTP URL).
const dlPage = `<title>dl</title>
<a href="/file.txt">get link</a>
<button onclick="location.href='/file.txt'">get button</button>
<button onclick="const a = document.createElement('a'); a.href = window.URL.createObjectURL(new Blob(['` + dlBody + `'], {type: 'text/plain'})); a.download = 'blob.txt'; a.click();">get blob</button>
<button onclick="const a = document.createElement('a'); a.href = '/file.txt'; a.download = 'http.txt'; a.click();">get http</button>`

// The probe lives in Firefox's privileged window (BiDi system access). It
// sets text/plain to Always Ask in the disposable handler database only.
// It records every window Firefox opens to ask
// (the helper-app dialog) and every download Firefox starts.
const probeJS = `(async () => {
  const g = Services.wm.getMostRecentWindow("navigator:browser");
  if (g.__dlprobe) { return "already"; }
  const st = g.__dlprobe = { windows: [], downloads: [] };
  const mime = Cc["@mozilla.org/mime;1"].getService(Ci.nsIMIMEService);
  const info = mime.getFromTypeAndExtension("text/plain", "txt");
  info.alwaysAskBeforeHandling = true;
  info.preferredAction = Ci.nsIHandlerInfo.alwaysAsk;
  Cc["@mozilla.org/uriloader/handler-service;1"].getService(Ci.nsIHandlerService).store(info);
  Services.ww.registerNotification({ observe(subject, topic) {
    if (topic !== "domwindowopened") { return; }
    const w = subject;
    w.addEventListener("load", () => {
      st.windows.push(String(w.location.href));
      st.wake?.();
      if (!String(w.location.href).includes("browser.xhtml")) { w.close(); }
    }, { once: true });
  } });
  const { Downloads } = ChromeUtils.importESModule("resource://gre/modules/Downloads.sys.mjs");
  const list = await Downloads.getList(Downloads.ALL);
  await list.addView({ onDownloadAdded(d) { st.downloads.push(d.source.url + " -> " + (d.target.path || "")); } });
  return "installed " + info.alwaysAskBeforeHandling + " " + info.preferredAction;
})()`

// The user-tab control waits for Firefox's window-open event. Agent calls
// have already returned the completed transfer, so they inspect immediately.
const stateJS = `(async () => {
  const st = Services.wm.getMostRecentWindow("navigator:browser").__dlprobe;
  if (%WAIT% && !st.windows.length) await new Promise(resolve => { st.wake = resolve; });
  delete st.wake;
  const out = JSON.stringify({ windows: st.windows.splice(0), downloads: st.downloads.splice(0) });
  return out;
})()`

type probeState struct {
	Windows   []string `json:"windows"`
	Downloads []string `json:"downloads"`
}

func dlProbe(ctx context.Context, t *testing.T, bc *bidi.Client, wait bool) probeState {
	t.Helper()
	var s probeState
	if err := json.Unmarshal([]byte(chromeEval(ctx, t, bc, strings.ReplaceAll(stateJS, "%WAIT%", strconv.FormatBool(wait)))), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// pickerShown reports a window Firefox opened to ask what to do with a file.
func pickerShown(s probeState) bool {
	for _, w := range s.Windows {
		if strings.Contains(w, "unknownContentType") || strings.Contains(w, "filepicker") || strings.Contains(w, "helperApp") {
			return true
		}
	}
	return false
}

func TestFirefoxDownloadPrompt(t *testing.T) { //nolint:paralleltest // one Firefox at a time
	if os.Getenv("HERMES_BROWSER_E2E") != "1" {
		t.Skip("set HERMES_BROWSER_E2E=1 to drive a throwaway headless Firefox")
	}
	if os.Getenv("HERMES_BROWSER_E2E_DESKTOP") != "" {
		t.Skip("headless only")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	b, bc := startFirefox(ctx, t)
	srv := serveOn(ctx, t, loopback, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, dlPage)
		case "/file.bin":
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = io.WriteString(w, dlBody)
		case "/file.txt":
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Disposition", `attachment; filename="file.txt"`)
			_, _ = io.WriteString(w, dlBody)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Logf("probe: %s", chromeEval(ctx, t, bc, probeJS))

	// The relay does not send a plugin version in Welcome. Supply the same
	// config message that a real device sends after connecting to the plugin.
	floor := os.Getenv("TALARIA_E2E_PLUGIN_FLOOR")
	if floor != "" {
		b.SetPluginVersion(floor)
	} else {
		b.SetPluginVersion("0.32.63") // first plugin that redeems tickets
	}
	t.Setenv("HERMES_BROWSER_E2E_DOWNLOAD", "1")
	pluginLayer(ctx, t, b, srv.URL, srv.URL, nil, "test_download_prompt")
	if floor != "" {
		st := dlProbe(ctx, t, bc, false)
		t.Logf("plugin %s: %+v", floor, st)
		if len(st.Windows) != 2 || !pickerShown(st) {
			t.Fatalf("want both attachment and blob prompts with plugin %s: %+v", floor, st)
		}
		return
	}
	if st := dlProbe(ctx, t, bc, false); pickerShown(st) || len(st.Downloads) != 0 {
		t.Fatalf("Firefox took over agent download: %+v", st)
	}
	// Positive control: same URL in the user's tab still opens Firefox's dialog.
	ctxID := newContext(ctx, t, bc, srv.URL+"/page")
	evalAsync(ctx, t, bc, ctxID, `document.querySelector("a").click()`)
	st := dlProbe(ctx, t, bc, true)
	t.Logf("user tab: %+v", st)
	if !pickerShown(st) {
		t.Errorf("no picker for user download: %+v", st)
	}
}
