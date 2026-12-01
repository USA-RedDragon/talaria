//go:build unix

package firefoxtest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/internal/browser/broker"
	"github.com/USA-RedDragon/talaria/internal/browser/transfer"
)

// uploadPage has a file input, a drop zone with no input, and a picker
// button that, like Gmail's paperclip, clicks a file input it creates and
// never puts in the document. Each reports the files it got.
const uploadPage = `<title>upload</title>
<input type="file" id="f" multiple aria-label="Attach input">
<div id="dz" role="region" aria-label="Drop files here" style="width:300px;height:80px;border:1px dashed">Drop files here</div>
<div id="pick" role="button" tabindex="0" aria-label="Attach files">Paperclip</div>
<pre id="out"></pre>
<script>
const out = document.getElementById("out");
async function report(kind, files) {
  const parts = [];
  for (const f of files) {
    const t = await f.text();
    parts.push(f.name + ":" + f.size + ":" + f.type + ":" + t.slice(0, 24));
  }
  out.textContent += kind + " " + parts.join(" | ") + "\n";
}
document.getElementById("f").addEventListener("change", (e) => report("input", e.target.files));
const dz = document.getElementById("dz");
dz.addEventListener("dragenter", (e) => { e.preventDefault(); dz.dataset.enter = "1"; });
dz.addEventListener("dragover", (e) => e.preventDefault());
dz.addEventListener("drop", (e) => { e.preventDefault(); report("dropped" + (dz.dataset.enter ? "" : " without dragenter"), e.dataTransfer.files); });
document.getElementById("pick").addEventListener("click", () => {
  const i = document.createElement("input");
  i.type = "file";
  i.addEventListener("change", () => report("picked", i.files));
  i.click();
});
</script>`

// editorPage has an editor like Gmail's body, Draft.js or Lexical: it takes
// text only from beforeinput (it cancels each one and applies it to its
// model), and it puts its model back over any other change to its DOM. The
// reply editor is like Gmail's body: it saves a draft only from a trusted
// input event that comes between a keydown and its keyup (measured on
// Gmail: neither a lone trusted insert nor a key that edits nothing saves
// one). A plain contenteditable takes the browser's own editing.
const editorPage = `<title>editor</title>
<div id="ed" contenteditable="true" role="textbox" aria-label="Message Body" style="min-height:40px;border:1px solid;white-space:pre-wrap"></div>
<p id="model"></p>
<div id="plain" contenteditable="true" role="textbox" aria-label="Plain editor" style="min-height:40px;border:1px solid">x</div>
<div id="reply" contenteditable="true" role="textbox" aria-label="Reply body" style="min-height:40px;border:1px solid"></div>
<p id="draft">no draft</p>
<p id="replyout">reply[]</p>
<div id="keys" contenteditable="true" role="textbox" aria-label="Keys editor" style="min-height:40px;border:1px solid"><div>first line</div><div>second line</div></div>
<p id="keysout">keys[]</p>
<script>
const keysEd = document.getElementById("keys");
keysEd.addEventListener("input", (e) => {
  if (e.isTrusted) document.getElementById("keysout").textContent = "keys[" + [...keysEd.childNodes].map((n) => n.textContent).join("|").replace(/\u00a0/g, " ") + "]";
});
const reply = document.getElementById("reply");
let keyDown = false;
let edited = false;
// Like Gmail's inline reply (2026-12-01), it types a key's character
// itself, after the edit, when the input inside that key did not insert
// exactly that character (Enter: a new line). An IME key (keyCode 229)
// names no character and is left to its input.
let pending = null;
const replayed = [];
reply.addEventListener("keydown", (e) => {
  keyDown = true;
  pending = e.keyCode !== 229 && (e.key.length === 1 || e.key === "Enter") ? e.key : null;
});
reply.addEventListener("input", (e) => {
  edited = edited || (keyDown && e.isTrusted);
  if (pending !== null && e.data === pending) pending = null;
});
reply.addEventListener("keyup", () => {
  keyDown = false;
  if (pending !== null) replayed.push(pending === "Enter" ? "\n" : pending);
  pending = null;
  if (edited) {
    document.getElementById("draft").textContent = "Draft saved[" + reply.innerText.trim().replace(/\n/g, "\\n") + "]";
  }
  clearTimeout(reply.replayTimer);
  reply.replayTimer = setTimeout(() => {
    if (replayed.length) {
      const d = document.createElement("div");
      d.textContent = replayed.splice(0).join("");
      reply.appendChild(d);
    }
    document.getElementById("replyout").textContent = "reply" + reply.childNodes.length + "[" + [...reply.childNodes].map((n) => n.textContent).join("|") + "]";
  }, 50);
});
let model = "old text";
const ed = document.getElementById("ed");
function render() {
  if (ed.textContent !== model) ed.textContent = model;
  document.getElementById("model").textContent = "model[" + model.replace(/\n/g, "\\n") + "]";
}
render();
ed.addEventListener("beforeinput", (e) => {
  e.preventDefault();
  const sel = getSelection();
  const all = sel.rangeCount > 0 && ed.textContent !== "" && sel.toString() === ed.textContent;
  const base = all ? "" : model;
  if (e.inputType === "insertText" || e.inputType === "insertReplacementText") model = base + (e.data || "");
  else if (e.inputType === "insertParagraph" || e.inputType === "insertLineBreak") model = base + "\n";
  else if (e.inputType === "insertFromPaste") model = base + (e.dataTransfer ? e.dataTransfer.getData("text/plain") : "");
  else if (e.inputType.startsWith("delete")) model = all ? "" : model.slice(0, -1);
  render();
  const r = document.createRange();
  r.selectNodeContents(ed);
  r.collapse(false);
  sel.removeAllRanges();
  sel.addRange(r);
});
new MutationObserver(render).observe(ed, { childList: true, characterData: true, subtree: true });
</script>`

// attachServer serves the attachment host: /signin sets the session cookie,
// /files/report.txt needs it, and /files/secret.txt is linked from nowhere.
func attachServer(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/signin":
		// Plain http, so the session cookie cannot be Secure.
		w.Header().Set("Set-Cookie", "att=1; Path=/; HttpOnly; SameSite=Lax")
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, "<title>attachments</title><p>signed in</p>")
	case "/files/report.txt", "/files/secret.txt":
		if c, err := r.Cookie("att"); err != nil || c.Value != "1" {
			http.Error(w, "no session", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Disposition", `attachment; filename="report.txt"`)
		_, _ = io.WriteString(w, "attachment body 123")
	default:
		http.NotFound(w, r)
	}
}

func TestFirefoxUploadTypeDownload(t *testing.T) { //nolint:paralleltest // one Firefox at a time
	if os.Getenv("HERMES_BROWSER_E2E") != "1" {
		t.Skip("set HERMES_BROWSER_E2E=1 to drive a throwaway headless Firefox")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	b, _ := startFirefox(ctx, t)
	att := serveOn(ctx, t, crossHost, http.HandlerFunc(attachServer))
	page := serveOn(ctx, t, loopback, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/upload":
			_, _ = io.WriteString(w, uploadPage)
		case "/editor":
			_, _ = io.WriteString(w, editorPage)
		case "/ticket":
			_, _ = io.WriteString(w, `<title>ticket</title><p>Ticket 42</p><a href="`+att.URL+`/files/report.txt">report.txt</a>`+
				`<script>fetch("`+att.URL+`/files/report.txt").then(() => document.title = "page fetch ok",`+
				` () => document.title = "page fetch failed");</script>`)
		default:
			http.NotFound(w, r)
		}
	}))
	var tab tabResult
	call(ctx, t, b, "tab_open", map[string]any{keyURL: page.URL + "/upload",
		keyGuard: map[string]any{keyVisit: []string{loopback}}}, &tab)

	uploadFlow(ctx, t, b, tab.TabID)
	richTypeFlow(ctx, t, b, tab.TabID, page.URL)
	downloadFlow(ctx, t, b, tab.TabID, page.URL, att.URL)
}

func openPlain(path string) (transfer.Source, error) {
	f, err := os.Open(path) //nolint:gosec // the test's own files
	if err != nil {
		return transfer.Source{}, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return transfer.Source{}, err
	}
	return transfer.Source{File: f, Size: fi.Size(), Path: path}, nil
}

func pageOut(ctx context.Context, t *testing.T, b *broker.Broker, tabID int, want string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	var text textResult
	for {
		call(ctx, t, b, "read_text", map[string]any{keyTab: tabID}, &text)
		if strings.Contains(text.Text, want) || time.Now().After(deadline) {
			return text.Text
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func uploadFlow(ctx context.Context, t *testing.T, b *broker.Broker, tabID int) {
	t.Helper()
	dir := t.TempDir()
	small := filepath.Join(dir, "note.txt")
	writeFile(t, small, []byte("hello upload"))
	big := filepath.Join(dir, "big.bin")
	// Over three chunks and over the 1 MiB native message limit.
	writeFile(t, big, bytes.Repeat([]byte("0123456789abcdef"), 1600*1024/16))
	guard := map[string]any{"upload_hosts": []string{loopback}}
	var snap snapResult
	call(ctx, t, b, "snapshot", map[string]any{keyTab: tabID}, &snap)
	input, zone, pick := refByName(snap.Snapshot, `"Attach input"`), refByName(snap.Snapshot, `"Drop files here"`),
		refByName(snap.Snapshot, `"Attach files"`)
	if input == "" || zone == "" || pick == "" {
		t.Fatalf("snapshot lacks the input, the drop zone or the picker button:\n%s", snap.Snapshot)
	}
	up := func(ref string, paths []string, g map[string]any) (json.RawMessage, error) {
		args := map[string]any{keyTab: tabID, keyRef: ref, "paths": paths}
		if g != nil {
			args[keyGuard] = g
		}
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, err
		}
		cctx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		return transfer.Upload(cctx, b, raw, openPlain)
	}
	if _, err := up(input, []string{small}, nil); err == nil || !strings.Contains(err.Error(), "needs the user's approval") {
		t.Errorf("upload without approval: err = %v", err)
	}
	res, err := up(input, []string{small, big}, guard)
	if err != nil {
		t.Fatalf("upload to the file input: %v", err)
	}
	t.Logf("upload to the input: %s", res)
	text := pageOut(ctx, t, b, tabID, "input ")
	if !strings.Contains(text, "input note.txt:12:text/plain") || !strings.Contains(text, "hello upload") ||
		!strings.Contains(text, "big.bin:1638400:") || !strings.Contains(text, "0123456789abcdef0123") {
		t.Errorf("the page did not get both files from the input: %q", text)
	}
	if res, err = up(zone, []string{small}, guard); err != nil {
		t.Fatalf("upload to the drop zone: %v", err)
	}
	t.Logf("upload to the drop zone: %s", res)
	if text = pageOut(ctx, t, b, tabID, "dropped "); !strings.Contains(text, "dropped note.txt:12:text/plain:hello upload") {
		t.Errorf("the drop zone did not get the file with dragenter, dragover and drop: %q", text)
	}
	if res, err = up(pick, []string{small}, guard); err != nil {
		t.Fatalf("upload through the picker button: %v", err)
	}
	t.Logf("upload through the picker button: %s", res)
	if text = pageOut(ctx, t, b, tabID, "picked "); !strings.Contains(text, "picked note.txt:12:text/plain:hello upload") {
		t.Errorf("the picker button's own input did not get the file: %q", text)
	}
	if _, err := up(input, []string{filepath.Join(dir, "missing.txt")}, guard); err == nil {
		t.Error("upload of a missing file worked")
	}
}

func richTypeFlow(ctx context.Context, t *testing.T, b *broker.Broker, tabID int, base string) {
	t.Helper()
	call(ctx, t, b, "navigate", map[string]any{keyTab: tabID, keyURL: base + "/editor"}, nil)
	var snap snapResult
	call(ctx, t, b, "snapshot", map[string]any{keyTab: tabID}, &snap)
	body, plain := refByName(snap.Snapshot, `"Message Body"`), refByName(snap.Snapshot, `"Plain editor"`)
	if body == "" || plain == "" {
		t.Fatalf("snapshot lacks the editors:\n%s", snap.Snapshot)
	}
	var res map[string]any
	call(ctx, t, b, "type", map[string]any{keyTab: tabID, keyRef: body, keyText: "Hello Gmail\nsecond line"}, &res)
	t.Logf("type into the beforeinput editor: %v", res)
	if res["exact"] != true {
		t.Errorf("the beforeinput editor's text was not reported exact: %v", res)
	}
	if text := pageOut(ctx, t, b, tabID, "model[Hello"); !strings.Contains(text, `model[Hello Gmail\nsecond line]`) {
		t.Errorf("the beforeinput editor's model = %q", text)
	}
	call(ctx, t, b, "type", map[string]any{keyTab: tabID, keyRef: plain, keyText: "plain typed"}, &res)
	t.Logf("type into the plain editor: %v", res)
	if text := pageOut(ctx, t, b, tabID, "plain typed"); !strings.Contains(text, "plain typed") ||
		strings.Contains(strings.ReplaceAll(text, "plain typed", ""), "\nx\n") {
		t.Errorf("the plain editor = %q", text)
	}
	reply := refByName(snap.Snapshot, `"Reply body"`)
	call(ctx, t, b, "type", map[string]any{keyTab: tabID, keyRef: reply, keyText: "Thanks, see you\nJacob"}, &res)
	t.Logf("type into the editor that saves only on key events: %v", res)
	if text := pageOut(ctx, t, b, tabID, "Draft saved["); !strings.Contains(text, `Draft saved[Thanks, see you\nJacob]`) {
		t.Errorf("the editor that saves on key events saved no draft of the exact text: %q", text)
	}
	if res["method"] != "insertText" {
		t.Errorf("type into the reply editor used %v, not the browser's insertText", res["method"])
	}
	// A long reply with blank lines, bullets, quotes and punctuation at the
	// line ends, as typed on Gmail when it added the ends again.
	lines := []string{"Hi team:", ""}
	for i := range 12 {
		lines = append(lines, "- Item "+string(rune('a'+i))+`: the "export" job's run went fine at 10:42, then stopped.`)
		if i%4 == 3 {
			lines = append(lines, "")
		}
	}
	lines = append(lines, "Next steps:", "", "Thanks,", "Jacob n")
	long := strings.Join(lines, "\n")
	call(ctx, t, b, "type", map[string]any{keyTab: tabID, keyRef: reply, keyText: long}, &res)
	t.Logf("type %d characters into the reply editor: %v", len(long), res)
	want := fmt.Sprintf("reply%d[%s]", len(lines), strings.Join(lines, "|"))
	if text := pageOut(ctx, t, b, tabID, "reply"+strconv.Itoa(len(lines))+"[Hi"); !strings.Contains(text, want) {
		t.Errorf("the reply editor does not hold exactly the long text in %d lines:\nwant %s\ngot  %q", len(lines), want, text)
	}
	if text := pageOut(ctx, t, b, tabID, `Draft saved[Hi team:`); !strings.Contains(text, `Draft saved[Hi team:\n`) {
		t.Errorf("the reply editor saved no draft of the long text: %q", text)
	}
	if res["exact"] != true {
		t.Errorf("type did not report the long text exact: %v", res)
	}
	editKeysFlow(ctx, t, b, tabID, refByName(snap.Snapshot, `"Keys editor"`))
}

// Default actions of editing keys in a contenteditable.
const (
	caretMoved = "caret moved"
	deleted    = "deleted"
)

// editKeysFlow presses editing keys in a contenteditable, as on Gmail's
// body: each must edit or move the caret through the browser's editor.
func editKeysFlow(ctx context.Context, t *testing.T, b *broker.Broker, tabID int, keys string) {
	t.Helper()
	steps := []struct{ key, action, out string }{
		{"Control+End", caretMoved, ""},
		{"Shift+Home", "selected", ""},
		{"Backspace", deleted, `keys[first line|]`},
		{"x", "typed", `keys[first line|x]`},
		{"Control+Home", caretMoved, ""},
		{"Delete", deleted, `keys[irst line|x]`},
		{"End", caretMoved, ""},
		{"Control+Backspace", deleted, `keys[irst |x]`},
		{"Enter", "new line", `keys[irst ||x]`},
	}
	for i, s := range steps {
		args := map[string]any{keyTab: tabID, keyKey: s.key}
		if i == 0 {
			args[keyRef] = keys
		}
		var pressed struct {
			DefaultAction string `json:"default_action"`
		}
		call(ctx, t, b, "press", args, &pressed)
		if pressed.DefaultAction != s.action {
			t.Errorf("press %s in the rich editor: default_action %q, want %q", s.key, pressed.DefaultAction, s.action)
		}
		if s.out != "" {
			if text := pageOut(ctx, t, b, tabID, s.out); !strings.Contains(text, s.out) {
				t.Errorf("after %s the rich editor is not %s: %q", s.key, s.out, text)
			}
		}
	}
}

func downloadFlow(ctx context.Context, t *testing.T, b *broker.Broker, tabID int, base, att string) {
	t.Helper()
	call(ctx, t, b, "navigate", map[string]any{keyTab: tabID, keyURL: att + "/signin",
		keyGuard: map[string]any{keyVisit: []string{crossHost}}}, nil)
	call(ctx, t, b, "navigate", map[string]any{keyTab: tabID, keyURL: base + "/ticket",
		keyGuard: map[string]any{keyVisit: []string{loopback}}}, nil)
	dir := t.TempDir()
	create := func(path, name string) (*os.File, string, error) {
		if path != "" {
			return nil, "", errors.New("the test gives no path")
		}
		f, err := transfer.CreateIn(dir, name)
		if err != nil {
			return nil, "", err
		}
		return f, f.Name(), nil
	}
	down := func(u string, g map[string]any) (json.RawMessage, error) {
		args := map[string]any{keyTab: tabID, keyURL: u}
		if g != nil {
			args[keyGuard] = g
		}
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, err
		}
		return transfer.Download(ctx, b, raw, create)
	}
	guard := map[string]any{"download_hosts": []string{crossHost}}
	if _, err := down(att+"/files/report.txt", nil); err == nil || !strings.Contains(err.Error(), "needs the user's approval") {
		t.Errorf("download without approval: err = %v", err)
	}
	if _, err := down(att+"/files/secret.txt", guard); err == nil || !strings.Contains(err.Error(), "does not link") {
		t.Errorf("download of a file the page does not link: err = %v", err)
	}
	res, err := down(att+"/files/report.txt", guard)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	t.Logf("download: %s", res)
	var out struct {
		Path string `json:"path"`
		Size int64  `json:"size"`
	}
	_ = json.Unmarshal(res, &out)
	got, err := os.ReadFile(out.Path)
	if err != nil || string(got) != "attachment body 123" || filepath.Base(out.Path) != "report.txt" {
		t.Errorf("downloaded %s = %q, %v", out.Path, got, err)
	}
	var tabs struct {
		Tabs []tabResult `json:"tabs"`
	}
	call(ctx, t, b, "tabs_list", map[string]any{}, &tabs)
	for _, tb := range tabs.Tabs {
		if tb.TabID == tabID {
			t.Logf("the page's own cross-origin fetch: %s", tb.Title)
		}
	}
}
