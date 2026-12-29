package web_test

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/readpos"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

func TestReadPositionMetrics(t *testing.T) {
	t.Parallel()
	reg := prometheus.NewRegistry()
	e := setupWith(t, func(_ *config.Config, opts *web.Options, _ *store.Store) { opts.Metrics = reg })
	c := client(t)
	m := login(t, e, c)
	const count = readpos.DefaultMaxPages*gateway.MaxTranscriptPage + 1
	msgs := make([]map[string]any, count)
	for i := range msgs {
		msgs[i] = map[string]any{kRole: roleAssistant, kText: loadReply}
	}
	const (
		compact = "compact"
		near    = "near"
		far     = "beyond-budget"
	)
	for _, id := range []string{near, far, "baseline"} {
		e.gw.AddSession(&gatewaytest.Session{ID: id, Messages: msgs})
	}
	rewritten := slices.Clone(msgs)
	rewritten[count-1] = map[string]any{keyRowKind: rowKindCompaction, kRole: roleSystem, kText: "retained handoff"}
	e.gw.AddSession(&gatewaytest.Session{ID: compact, Messages: rewritten})
	for _, tc := range []struct {
		id, text string
		key      int64
	}{{near, loadReply, count}, {compact, loadReply, count - gateway.MaxTranscriptPage}, {compact, loadReply, count}, {far, loadReply, 1}} {
		k := hub.ReadKey{RowID: tc.key, Hash: readpos.Hash(roleAssistant, tc.text, tc.key)}
		if _, err := e.store.AdvanceRead(t.Context(), userAlice, "pc", tc.id, k, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{near, compact, far, "baseline"} {
		if status := apiJSON(t, c, http.MethodGet, e.url+"/api/sessions/pc/"+id+"/read", m.CSRF, nil, nil); status != http.StatusOK {
			t.Fatal(status)
		}
	}
	if status := putRead(t, c, e.url+"/api/sessions/pc/"+near+"/read", m.CSRF, map[string]bool{fieldUnread: false}, nil); status != http.StatusOK {
		t.Fatal(status)
	}
	w := httptest.NewRecorder()
	promhttp.HandlerFor(reg, promhttp.HandlerOpts{}).ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	for _, want := range []string{
		`hermes_hub_read_pages_sum{marker="key",method="PUT",outcome="saved"} 1`,
		`hermes_hub_read_pages_sum{marker="key",method="GET",outcome="saved"} 1`,
		`hermes_hub_read_pages_sum{marker="key",method="GET",outcome="history"} 2`,
		`hermes_hub_read_pages_sum{marker="key",method="GET",outcome="budget"} 40`,
		`hermes_hub_read_pages_sum{marker="baseline",method="GET",outcome="budget"} 40`,
	} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("metrics missing %s", want)
		}
	}
}

func TestReadPositionFallbackRetainsPageBudget(t *testing.T) {
	t.Parallel()
	e := setup(t)
	msgs := make([]map[string]any, (readpos.DefaultMaxPages+1)*gateway.MaxTranscriptPage)
	for i := range msgs {
		msgs[i] = map[string]any{kRole: roleUser, kText: loadReply}
	}
	msgs[0][kRole] = roleAssistant
	e.gw.AddSession(&gatewaytest.Session{ID: "s2", Messages: msgs})
	c := client(t)
	m := login(t, e, c)
	key := hub.ReadKey{RowID: 1, Hash: readpos.Hash(roleAssistant, loadReply, 1)}
	if _, err := e.store.AdvanceRead(t.Context(), userAlice, "pc", "s2", key, true); err != nil {
		t.Fatal(err)
	}
	u := e.url + "/api/sessions/pc/s2/read"
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		before := transcriptCalls(e)
		var got readJSON
		var status int
		if method == http.MethodGet {
			status = apiJSON(t, c, method, u, "", nil, &got)
		} else {
			status = putRead(t, c, u, m.CSRF, map[string]bool{fieldUnread: false}, &got)
		}
		if status != http.StatusOK || got.Key != rowKey(roleAssistant, loadReply, 1) || got.NextKey != "" || got.Unread || got.State != string(readpos.Saved) {
			t.Fatalf("%s: %d %+v", method, status, got)
		}
		if calls := transcriptCalls(e) - before; calls != readpos.DefaultMaxPages {
			t.Errorf("%s spent %d pages, want %d", method, calls, readpos.DefaultMaxPages)
		}
	}
}

func TestMarkReadReadsNewestPageOnce(t *testing.T) {
	t.Parallel()
	e := setup(t)
	msgs := make([]map[string]any, (readpos.DefaultMaxPages+1)*gateway.MaxTranscriptPage)
	for i := range msgs {
		msgs[i] = map[string]any{kRole: roleAssistant, kText: loadReply}
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "s2", Messages: msgs})
	c := client(t)
	m := login(t, e, c)
	u := e.url + "/api/sessions/pc/s2/read"
	var got readJSON
	before := transcriptCalls(e)
	if s := putRead(t, c, u, m.CSRF, map[string]bool{fieldUnread: false}, &got); s != http.StatusOK ||
		got.Accepted == nil || !*got.Accepted || got.Key != rowKey(roleAssistant, loadReply, int64(len(msgs))) || got.NextKey != "" || got.Unread {
		t.Fatalf("mark read: %d %+v", s, got)
	}
	if calls := transcriptCalls(e) - before; calls != 1 {
		t.Fatalf("mark read issued %d transcript calls, want 1", calls)
	}
	before = transcriptCalls(e)
	if s := apiJSON(t, c, http.MethodGet, u, "", nil, &got); s != http.StatusOK || got.Key == "" || got.NextKey != "" || got.Unread {
		t.Fatalf("read after mark: %d %+v", s, got)
	}
	if calls := transcriptCalls(e) - before; calls != 1 {
		t.Fatalf("get read issued %d transcript calls, want 1", calls)
	}
}

const (
	keyRowKind        = "row_kind"
	rowKindCompaction = "compaction"
	loadReply         = "reply"
	loadWarm          = "warm"
	laterActivity     = "later activity"
	finalSeq          = "0.5"
)

func transcriptCalls(e *hubEnv) int {
	n := 0
	for _, c := range e.gw.Calls() {
		if c.Method == gateway.MethodTranscript {
			n++
		}
	}
	return n
}

// The read marker, its next reply and the initial history window should cost
// one walk, even when the anchor is more than a page back. A new request
// must see a fresh transcript, not a cached window from a previous visit.
func TestOpeningReadWalksEachPageOnce(t *testing.T) {
	t.Parallel()
	e := setup(t)
	msgs := make([]map[string]any, gateway.MaxTranscriptPage+100)
	for i := range msgs {
		msgs[i] = map[string]any{kRole: roleAssistant, kText: loadReply}
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "s2", Messages: msgs})
	c := client(t)
	m := login(t, e, c)
	u := e.url + "/api/sessions/pc/s2/read"
	k := hub.ReadKey{RowID: 50, Hash: readpos.Hash(roleAssistant, loadReply, 50)}
	if _, err := e.store.AdvanceRead(t.Context(), userAlice, "pc", "s2", k, false); err != nil {
		t.Fatal(err)
	}
	e.gw.SlowTranscript(40 * time.Millisecond)
	for _, name := range []string{"cold", loadWarm} {
		before := transcriptCalls(e)
		started := time.Now()
		var got struct {
			readJSON
			Window *historyJSON `json:"window"`
		}
		if status := apiJSON(t, c, http.MethodGet, u+"?window=1", "", nil, &got); status != http.StatusOK || got.NextKey != rowKey(roleAssistant, loadReply, 51) {
			t.Fatalf("read: %d %+v", status, got)
		}
		h := got.Window
		if h == nil { // Older hubs require a separate walk for the same window.
			h = &historyJSON{}
			if status := apiJSON(t, c, http.MethodGet, e.url+"/api/sessions/pc/s2/history?around="+got.NextKey, "", nil, h); status != http.StatusOK {
				t.Fatal(status)
			}
		}
		calls := transcriptCalls(e) - before
		t.Logf("%s first history content: %v, %d transcript calls", name, time.Since(started), calls)
		if calls != 2 || !h.Found || len(h.Rows) != 61 || h.Rows[30].RowID != 51 || !h.HasAfter || !h.HasBefore {
			t.Errorf("%s: %d calls, %d rows, anchor %q", name, calls, len(h.Rows), h.Key)
		}
	}
	before := transcriptCalls(e)
	var got readJSON
	if status := putRead(t, c, u, m.CSRF, map[string]string{fieldKey: rowKey(roleAssistant, loadReply, 51)}, &got); status != http.StatusOK || got.NextKey != rowKey(roleAssistant, loadReply, 52) {
		t.Fatalf("put: %d %+v", status, got)
	}
	if n := transcriptCalls(e) - before; n != 2 {
		t.Errorf("PUT walked %d pages, want 2", n)
	}
}

// Time the first actual step, not headers or an SSE keepalive. A slow parent
// resume and the end-of-transcript probe must not be on that critical path.
func TestSubagentStreamFirstPageBeforeParentResume(t *testing.T) {
	t.Parallel()
	e := activityEnv(t)
	e.gw.SetCapabilities(gateway.CapTranscriptToolDetails)
	e.gw.AddChildRows("s1", subA, append(seenSteps(nil), map[string]any{kRole: roleAssistant, kText: loadReply})...)
	c := client(t)
	login(t, e, c)
	e.gw.SlowResume(func(string) time.Duration { return 220 * time.Millisecond })
	e.gw.SlowTranscript(60 * time.Millisecond)
	for _, name := range []string{"cold", loadWarm} {
		if name == loadWarm {
			e.gw.AddChildRows("s1", subA, map[string]any{kRole: roleAssistant, kText: "next"})
		}
		before := len(e.gw.Calls())
		start := time.Now()
		r, stop := stream(t, c, e.url+streamA, "")
		first := readEvents(t, r, "subagent.step")
		var pages, resumes int
		for _, call := range e.gw.Calls()[before:] {
			switch call.Method {
			case gateway.MethodTranscript:
				pages++
			case gateway.MethodSessionResume:
				resumes++
			}
		}
		t.Logf("%s first SSE step: %v, %d transcripts, %d resumes", name, time.Since(start), pages, resumes)
		if pages > 1 || resumes != 0 || first[0].id != "0.1" {
			t.Errorf("%s waited for %d pages and %d resumes, step %q", name, pages, resumes, first[0].id)
		}
		events := readEvents(t, r, "subagent.state")
		stop()
		if name == loadWarm && (len(events) < 2 || events[len(events)-2].id != finalSeq) {
			t.Fatalf("warm stream missed new row: %+v", events)
		}
	}
}

// The child pager may name a continuation even on its final empty page.
// A small chat cannot have enough rows before the anchor to satisfy the
// default count, but that must not turn one load into a full budget walk.
func TestHistoryStopsAtEmptyChildPage(t *testing.T) {
	t.Parallel()
	e := activityEnv(t)
	e.gw.AddChildRows("s1", subA, map[string]any{kRole: roleUser, kText: goalRead}, map[string]any{kRole: roleAssistant, kText: "done"})
	c := client(t)
	login(t, e, c)
	var got historyJSON
	url := e.url + activityBase + "/history?subagent=" + subA + "&around=" + rowKey(roleAssistant, "done", 2)
	if status := apiJSON(t, c, http.MethodGet, url, "", nil, &got); status != http.StatusOK || !got.Found || !sameIDs(got.ids(), 1, 2) {
		t.Fatalf("history: %d %+v", status, got)
	}
	if n := transcriptCalls(e); n > 2 || got.HasBefore {
		t.Errorf("%d RPCs, has_before=%v; expected end after empty page", n, got.HasBefore)
	}
}

// A rewrite during a warm open must replay retained steers too: the old
// sequence number no longer describes the beginning of the new epoch.
func TestSubagentStreamResetReplaysStoredSteer(t *testing.T) {
	t.Parallel()
	e := activityEnv(t)
	e.gw.SetCapabilities(gateway.CapTranscriptToolDetails)
	e.gw.AddChildRows("s1", subA, firstSteps()...)
	c := client(t)
	m := login(t, e, c)
	steps(t, c, e.url+eventsA)
	if resp, _ := post(t, c, e.url+activityBase+steerA, m.CSRF, "", map[string]string{kText: "retained steer"}); resp.StatusCode != http.StatusAccepted {
		t.Fatal(resp.StatusCode)
	}
	e.gw.RewriteChild("s1", subA, map[string]any{kRole: roleUser, kText: goalRead}, map[string]any{kRole: roleAssistant, kText: "rewritten"})
	r, stop := stream(t, c, e.url+streamA, "")
	defer stop()
	evs := readEvents(t, r, "subagent.state")
	var reset bool
	var ids []string
	for _, ev := range evs {
		if ev.kind == "subagent.reset" {
			reset = true
		}
		if reset && ev.kind == "subagent.step" {
			ids = append(ids, ev.id)
		}
	}
	if len(ids) != 3 || ids[0] != "1.5" || ids[2] != "1.7" {
		t.Fatalf("steps after reset: %v", ids)
	}
}

// A stored image call is visible but not complete when a live read fails.
// Its finish lands without a parent wake. Keepalives must not restart the
// poll timer or the panel stays stuck on a running card indefinitely.
func TestSubagentStreamRecoversImageResultWithoutWake(t *testing.T) {
	t.Parallel()
	e := setupWith(t, func(_ *config.Config, o *web.Options, _ *store.Store) { o.KeepAlive = 40 * time.Millisecond })
	e.gw.SetCapabilities(gateway.CapTranscriptToolDetails)
	rows := seenSteps(nil)
	e.gw.AddChildRows("s1", subA, rows[:2]...)
	c := client(t)
	login(t, e, c)
	if got := steps(t, c, e.url+eventsA); len(got.Events) != 2 {
		t.Fatalf("seed: %d events", len(got.Events))
	}
	e.gw.RefuseCalls(gateway.MethodTranscript, "runtime_draining")
	c.Timeout = 7 * time.Second
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.url+streamA, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	r := bufio.NewReader(resp.Body)
	evs := readEvents(t, r, "subagent.state")
	if len(evs) != 3 || !strings.Contains(string(evs[1].data), "v1") || !strings.Contains(string(evs[2].data), `"live":false`) {
		t.Fatal("expected stored image call and failed live read")
	}
	e.gw.AddChildRows("s1", subA, rows[2], map[string]any{kRole: roleAssistant, kText: laterActivity})
	e.gw.RefuseCalls(gateway.MethodTranscript, "")
	started := time.Now()
	for _, want := range []string{`"tool_call_id":"v1"`, laterActivity} {
		got := readEvents(t, r, "subagent.step")
		if !strings.Contains(string(got[len(got)-1].data), want) {
			t.Fatalf("missing step %s", want)
		}
	}
	t.Logf("finish and subsequent activity after %v without a wake", time.Since(started))
}

// Exercise the actual running card across an offline read without navigating,
// refreshing, or publishing another wake from the parent.
func TestSubagentStreamImageFinishChrome(t *testing.T) {
	t.Parallel()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	chrome := chromePath(t)
	e := setupWith(t, func(_ *config.Config, o *web.Options, _ *store.Store) { o.KeepAlive = 100 * time.Millisecond })
	e.gw.AddSession(&gatewaytest.Session{ID: "s1", Title: titleFirst, Live: true, StartedAt: 100,
		Messages:  []map[string]any{{kRole: roleUser, kText: "parent chat"}},
		Subagents: []gateway.SubagentRow{{SubagentID: subA, Goal: goalRead, Status: optr(statusRunning), AcceptingSteer: optr(true)}},
	})
	e.gw.SetCapabilities(gateway.CapTranscriptToolDetails)
	rows := seenSteps(nil)
	e.gw.AddChildRows("s1", subA, rows[:2]...)
	if seed, err := e.svc.SubagentEvents(t.Context(), userAlice, "pc", "s1", subA, 0); err != nil || len(seed.Events) != 2 {
		t.Fatalf("seed: %d %v", len(seed.Events), err)
	}
	e.gw.RefuseCalls(gateway.MethodTranscript, "not_found")
	finish := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		e.gw.AddChildRows("s1", subA, rows[2], map[string]any{kRole: roleAssistant, kText: laterActivity})
		e.gw.RefuseCalls(gateway.MethodTranscript, "")
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(finish.Close)
	cmd := browserCmd(t.Context(), t, node, filepath.Join("testdata", "seenimg", "catchup.js"), chrome, e.url, t.TempDir(), finish.URL)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Logf("%s", out)
}

// The optional window travels only on the initiating GET, never in ordinary
// read responses. A page boundary must not launch a speculative extra read.
func TestOpeningReadWindowScope(t *testing.T) {
	t.Parallel()
	e := setup(t)
	msgs := make([]map[string]any, gateway.MaxTranscriptPage+30)
	for i := range msgs {
		msgs[i] = map[string]any{kRole: roleAssistant, kText: loadReply}
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "s2", Messages: msgs})
	c := client(t)
	login(t, e, c)
	u := e.url + "/api/sessions/pc/s2/read"
	for _, tc := range []struct {
		at    int64
		query string
		want  bool
	}{{90, "", false}, {91, "?window=1", true}} {
		k := hub.ReadKey{RowID: tc.at, Hash: readpos.Hash(roleAssistant, loadReply, tc.at)}
		if _, err := e.store.AdvanceRead(t.Context(), userAlice, "pc", "s2", k, false); err != nil {
			t.Fatal(err)
		}
		before := transcriptCalls(e)
		var got struct {
			readJSON
			Window *historyJSON `json:"window"`
		}
		if status := apiJSON(t, c, http.MethodGet, u+tc.query, "", nil, &got); status != http.StatusOK || got.NextKey != rowKey(roleAssistant, loadReply, tc.at+1) || (got.Window != nil) != tc.want || transcriptCalls(e)-before != 1 {
			t.Fatalf("read at %d: status %d, next %q, window %v, calls %d", tc.at, status, got.NextKey, got.Window != nil, transcriptCalls(e)-before)
		}
	}
}

func TestReadExtendsOpeningWindowWithoutRewalking(t *testing.T) {
	t.Parallel()
	e := setup(t)
	msgs := make([]map[string]any, 10*gateway.MaxTranscriptPage+30)
	for i := range msgs {
		msgs[i] = map[string]any{kRole: roleAssistant, kText: strings.Repeat(loadReply, 175)}
	}
	msgs[30][kText], msgs[31][kText] = loadReply, loadReply
	e.gw.AddSession(&gatewaytest.Session{ID: "s2", Messages: msgs})
	c := client(t)
	login(t, e, c)
	key := hub.ReadKey{RowID: 31, Hash: readpos.Hash(roleAssistant, loadReply, 31)}
	if _, err := e.store.AdvanceRead(t.Context(), userAlice, "pc", "s2", key, false); err != nil {
		t.Fatal(err)
	}
	var got struct {
		readJSON
		Window *historyJSON `json:"window"`
	}
	u := e.url + "/api/sessions/pc/s2/read?window=1"
	if status := apiJSON(t, c, http.MethodGet, u, "", nil, &got); status != http.StatusOK || got.NextKey != rowKey(roleAssistant, loadReply, 32) {
		t.Fatalf("read: %d %+v", status, got)
	}
	if h := got.Window; h == nil || !h.Found || h.Key != got.NextKey || len(h.Rows) != 61 || h.Rows[0].RowID != 2 || !h.HasBefore || !h.HasAfter {
		t.Fatalf("opening window = %+v", h)
	}
	if n := transcriptCalls(e); n != 11 {
		t.Fatalf("read walked %d pages, want 11", n)
	}
}

func TestCompletedReadReturnsHistoryFromSameWalk(t *testing.T) {
	t.Parallel()
	e := setup(t)
	const next = 2500
	msgs := make([]map[string]any, 10*gateway.MaxTranscriptPage)
	for i := range msgs {
		msgs[i] = map[string]any{kRole: roleUser, kText: strings.Repeat(loadReply, 175)}
	}
	for _, i := range []int{0, next - 1, len(msgs) - 1} {
		msgs[i][kRole], msgs[i][kText] = roleAssistant, loadReply
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "s2", Messages: msgs})
	c := client(t)
	login(t, e, c)
	key := hub.ReadKey{RowID: 1, Hash: readpos.Hash(roleAssistant, loadReply, 1)}
	if _, err := e.store.AdvanceRead(t.Context(), userAlice, "pc", "s2", key, false); err != nil {
		t.Fatal(err)
	}
	var got struct {
		readJSON
		Window *historyJSON `json:"window"`
	}
	u := e.url + "/api/sessions/pc/s2/read?window=tail"
	if status := apiJSON(t, c, http.MethodGet, u, "", nil, &got); status != http.StatusOK || got.NextKey != rowKey(roleAssistant, loadReply, next) {
		t.Fatalf("read: %d %+v", status, got)
	}
	if h := got.Window; h == nil || !h.Found || h.Key != got.NextKey || len(h.Rows) != 51 || h.Rows[0].RowID != next || !h.HasBefore || !h.HasAfter {
		t.Fatalf("tail window = %+v", h)
	}
	if n := transcriptCalls(e); n != 10 {
		t.Fatalf("read walked %d pages, want 10", n)
	}
}

func TestSubagentStreamStoredStepsStayScoped(t *testing.T) {
	t.Parallel()
	e := activityEnv(t)
	e.gw.SetCapabilities(gateway.CapTranscriptToolDetails)
	e.gw.AddChildRows("s1", subA, firstSteps()...)
	alice := client(t)
	login(t, e, alice)
	steps(t, alice, e.url+eventsA)
	e.is.as("sub-bob", userBob, "family")
	bob := client(t)
	login(t, e, bob)
	if resp, body := get(t, bob, e.url+streamA); resp.StatusCode != http.StatusForbidden || strings.Contains(body, goalRead) {
		t.Fatalf("other user got status %d", resp.StatusCode)
	}
	k := hub.SubagentKey{User: userAlice, BackendID: "pc", SessionID: "s2", SubagentID: subA}
	page, err := e.svc.SubagentStreamPage(t.Context(), k, 0, 0)
	if err != nil || len(page.Events) != 0 {
		t.Fatalf("wrong parent: %v, %d steps", err, len(page.Events))
	}
}

// A reconnect or second viewer may be many stored pages behind. Flushing
// each page should not cost another gateway round trip to the same cursor.
func TestSubagentStreamDrainsStoredPagesBeforeLiveRead(t *testing.T) {
	t.Parallel()
	e := activityEnv(t)
	k := hub.SubagentKey{User: userAlice, BackendID: "pc", SessionID: "s1", SubagentID: subA}
	events := make([]hub.SubagentEvent, 507)
	for i := range events {
		events[i] = hub.SubagentEvent{Type: hub.StepSteer, Text: loadReply}
	}
	if ok, err := e.store.AppendSubagentEvents(t.Context(), k, "", "", false, events); err != nil || !ok {
		t.Fatalf("seed: %v %v", ok, err)
	}
	p, err := e.svc.SubagentStreamPage(t.Context(), k, 0, 0)
	if err != nil || len(p.Events) != 500 || !p.More {
		t.Fatalf("first: %d events, %v", len(p.Events), err)
	}
	p, err = e.svc.SubagentStreamPage(t.Context(), k, 0, 500)
	if err != nil || len(p.Events) != 7 || !p.More || transcriptCalls(e) != 0 {
		t.Fatalf("second: %d events, %v; %d premature gateway calls", len(p.Events), err, transcriptCalls(e))
	}
	p, err = e.svc.SubagentStreamPage(t.Context(), k, 0, 507)
	if err != nil || !p.Live || p.More || transcriptCalls(e) != 1 {
		t.Fatalf("sync: live=%v more=%v err=%v, %d calls", p.Live, p.More, err, transcriptCalls(e))
	}
}

// The parent may no longer be subscribed when a panel reopens. Its
// session.resume must not block the live finish of a cached running call.
func TestSubagentStreamCatchesUpBeforeSlowParent(t *testing.T) {
	t.Parallel()
	e := activityEnv(t)
	e.gw.SetCapabilities(gateway.CapTranscriptToolDetails)
	rows := seenSteps(nil)
	e.gw.AddChildRows("s1", subA, rows[:2]...)
	c := client(t)
	login(t, e, c)
	steps(t, c, e.url+eventsA)
	e.gw.AddChildRows("s1", subA, rows[2], map[string]any{kRole: roleAssistant, kText: laterActivity})
	e.gw.SlowResume(func(string) time.Duration { return 400 * time.Millisecond })
	start := time.Now()
	r, stop := stream(t, c, e.url+streamA, "")
	defer stop()
	evs := readEvents(t, r, "subagent.state")
	if len(evs) != 5 || !strings.Contains(string(evs[3].data), laterActivity) || !strings.Contains(string(evs[2].data), `"tool_call_id":"v1"`) {
		t.Fatal("missing image result or later activity")
	}
	t.Logf("stored call through live finish: %v", time.Since(start))
	for _, call := range e.gw.Calls() {
		if call.Method == gateway.MethodSessionResume {
			t.Fatal("catchup blocked on parent resume")
		}
	}
}
