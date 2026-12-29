package web_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/hub"
	"github.com/USA-RedDragon/talaria/hub/internal/readpos"
)

const (
	seekCapability = gateway.CapTranscriptSeek
	seekSession    = "s2"
	roleSystem     = "system"
)

func seekFixture(t *testing.T, legacy bool) (*hubEnv, *http.Client, string, string, int64) {
	t.Helper()
	e := setup(t)
	if !legacy {
		e.gw.SetCapabilities(seekCapability)
	}
	msgs := make([]map[string]any, (readpos.DefaultMaxPages+2)*gateway.MaxTranscriptPage)
	for i := range msgs {
		msgs[i] = map[string]any{kRole: roleAssistant, kText: loadReply}
	}
	msgs[1] = map[string]any{keyRowKind: rowKindCompaction, kRole: roleSystem, kText: "shortened"}
	e.gw.AddSession(&gatewaytest.Session{ID: seekSession, Messages: msgs})
	c := client(t)
	m := login(t, e, c)
	return e, c, m.CSRF, e.url + "/api/sessions/pc/s2/read", int64(len(msgs))
}

func testReadKey(id int64) hub.ReadKey {
	return hub.ReadKey{RowID: id, Hash: readpos.Hash(roleAssistant, loadReply, id)}
}

func checkTranscriptCalls(t *testing.T, e *hubEnv, before, want int) {
	t.Helper()
	got := transcriptCalls(e) - before
	t.Logf("transcript RPCs: %d", got)
	if got != want {
		t.Errorf("transcript RPCs = %d, want %d", got, want)
	}
}

func TestReadSeekDeepCompactedTrail(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, state, key, next string
		legacy                 bool
		calls                  int
	}{
		{"paging", string(readpos.Saved), rowKey(roleAssistant, loadReply, 2), "", true, readpos.DefaultMaxPages},
		{"seek", string(readpos.History), rowKey(roleAssistant, loadReply, 1), rowKey(roleAssistant, loadReply, 3), false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, c, _, u, _ := seekFixture(t, tc.legacy)
			for _, id := range []int64{1, 2} {
				if moved, err := e.store.AdvanceRead(t.Context(), userAlice, "pc", seekSession, testReadKey(id), true); err != nil || !moved {
					t.Fatalf("seed %d: %v %v", id, moved, err)
				}
			}
			var got struct {
				readJSON
				Window *historyJSON `json:"window"`
			}
			before := transcriptCalls(e)
			status := apiJSON(t, c, http.MethodGet, u+"?window=1", "", nil, &got)
			checkTranscriptCalls(t, e, before, tc.calls)
			if status != http.StatusOK || got.Key != tc.key || got.State != tc.state || got.NextKey != tc.next || got.Unread != !tc.legacy {
				t.Fatalf("read: %d %+v", status, got)
			}
			if !tc.legacy {
				if h := got.Window; h == nil || !h.Found || h.Key != tc.next || len(h.Rows) != 33 || h.Rows[2].RowID != 3 || h.HasBefore || !h.HasAfter {
					t.Fatalf("opening window: %+v", h)
				}
			}
		})
	}
}
func TestReadSeekPutVerifiesTheClientKey(t *testing.T) {
	t.Parallel()
	e, c, csrf, u, newest := seekFixture(t, false)
	key, next := rowKey(roleAssistant, loadReply, 1), rowKey(roleAssistant, loadReply, 3)
	for _, tc := range []struct {
		submit, key, next, reason string
	}{
		{key, key, next, ""},
		{"2.deadbeef", key, next, "history"},
		{rowKey(roleAssistant, loadReply, newest), rowKey(roleAssistant, loadReply, newest), "", ""},
	} {
		before := transcriptCalls(e)
		var got readJSON
		status := putRead(t, c, u, csrf, map[string]string{fieldKey: tc.submit}, &got)
		checkTranscriptCalls(t, e, before, 2)
		if status != http.StatusOK || got.Accepted == nil || *got.Accepted != (tc.reason == "") || got.Reason != tc.reason ||
			got.Key != tc.key || got.NextKey != tc.next || got.Unread != (tc.next != "") {
			t.Errorf("put %q: %d %+v", tc.submit, status, got)
		}
	}
}

func TestReadSeekHistoryUsesTheEffectiveAnchor(t *testing.T) {
	t.Parallel()
	e, c, _, u, _ := seekFixture(t, false)
	u = strings.TrimSuffix(u, "/read") + "/history?"
	key := rowKey(roleAssistant, loadReply, 100)
	for _, tc := range []struct {
		query string
		rows  []int64
		found bool
	}{
		{qAround + "=" + key + "&before=1&after=1", []int64{99, 100, 101}, true},
		{qBefore + "=" + key + "&limit=1", []int64{99}, true},
		{qBefore + "=100.deadbeef&limit=1", []int64{99, 100}, false},
		{qAfter + "=100.deadbeef&limit=1", []int64{101}, false},
	} {
		before := transcriptCalls(e)
		var h historyJSON
		status := apiJSON(t, c, http.MethodGet, u+tc.query, "", nil, &h)
		checkTranscriptCalls(t, e, before, 1)
		if status != http.StatusOK || h.Found != tc.found || h.Key != key || !sameIDs(h.ids(), tc.rows...) || !h.HasBefore || !h.HasAfter {
			t.Errorf("%s: %d %+v", tc.query, status, h)
		}
	}
}
func TestReadSeekBaselineAndGrowth(t *testing.T) {
	t.Parallel()
	e, c, csrf, u, newest := seekFixture(t, false)
	_, base, err := e.store.ChatMarks(t.Context(), userAlice)
	if err != nil {
		t.Fatal(err)
	}
	e.gw.AddSession(&gatewaytest.Session{ID: seekSession, Messages: []map[string]any{
		{kRole: roleAssistant, kText: loadReply, keyRowID: 1, kTimestamp: float64(base.Unix() - 1)},
		{kRole: roleUser, kText: loadReply, keyRowID: 2, kTimestamp: float64(base.Unix() + 1)},
		{kRole: roleAssistant, kText: loadReply, keyRowID: 3, kTimestamp: float64(base.Unix() + 1)},
		{kRole: roleAssistant, kText: loadReply, keyRowID: newest, kTimestamp: float64(base.Unix() + 2)},
	}})
	before := transcriptCalls(e)
	var got readJSON
	if status := apiJSON(t, c, http.MethodGet, u, "", nil, &got); status != http.StatusOK || got.State != string(readpos.Baseline) ||
		got.Key != "" || got.NextKey != rowKey(roleAssistant, loadReply, 3) || !got.Unread {
		t.Fatalf("baseline read: %d %+v", status, got)
	}
	checkTranscriptCalls(t, e, before, 1)
	before = transcriptCalls(e)
	key := rowKey(roleAssistant, loadReply, newest)
	if status := putRead(t, c, u, csrf, map[string]string{"mark": "read"}, &got); status != http.StatusOK || got.Accepted == nil ||
		!*got.Accepted || got.Key != key || got.NextKey != "" || got.Unread {
		t.Fatalf("explicit read: %d %+v", status, got)
	}
	checkTranscriptCalls(t, e, before, 2)
	session, ok := e.gw.Session(seekSession)
	if !ok {
		t.Fatal("fixture session disappeared")
	}
	session.Messages = append(session.Messages, map[string]any{kRole: roleAssistant, kText: loadReply, keyRowID: newest + 1})
	e.gw.AddSession(&session)
	before = transcriptCalls(e)
	if status := apiJSON(t, c, http.MethodGet, u, "", nil, &got); status != http.StatusOK || got.Key != key ||
		got.NextKey != rowKey(roleAssistant, loadReply, newest+1) || !got.Unread {
		t.Fatalf("grown read: %d %+v", status, got)
	}
	checkTranscriptCalls(t, e, before, 1)
}

func TestReadSeekUnavailableDoesNotWalk(t *testing.T) {
	t.Parallel()
	e, c, csrf, u, _ := seekFixture(t, false)
	key := rowKey(roleAssistant, loadReply, 1)
	if moved, err := e.store.AdvanceRead(t.Context(), userAlice, "pc", seekSession, testReadKey(1), true); err != nil || !moved {
		t.Fatalf("seed: %v %v", moved, err)
	}
	e.gw.RefuseCalls(gateway.MethodTranscript, "invalid_params")
	before := len(e.gw.Calls())
	var got readJSON
	if status := putRead(t, c, u, csrf, map[string]string{fieldKey: rowKey(roleAssistant, loadReply, 3)}, &got); status != http.StatusOK ||
		got.Accepted == nil || *got.Accepted || got.Reason != "unverified" || got.Key != key || got.NextKey != "" || got.Unread {
		t.Fatalf("refused seek: %d %+v", status, got)
	}
	n := 0
	for _, call := range e.gw.Calls()[before:] {
		if call.Method == gateway.MethodTranscript {
			n++
			if _, ok := call.Params["seek"]; !ok {
				t.Fatalf("refused seek fell back to a transcript page: %+v", call)
			}
		}
	}
	if n != 2 {
		t.Fatalf("transcript calls: %d, want 2 seeks", n)
	}
}

func TestReadSeekProbesUncertainCapabilitiesWithoutWalking(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.gw.RefuseCalls(gateway.MethodRuntimeDescribe, "invalid_params")
	c := client(t)
	login(t, e, c)
	var got readJSON
	before := transcriptCalls(e)
	if status := apiJSON(t, c, http.MethodGet, e.url+"/api/sessions/pc/s1/read", "", nil, &got); status != http.StatusOK || got.State != string(readpos.None) {
		t.Fatalf("capability error: %d %+v", status, got)
	}
	checkTranscriptCalls(t, e, before, 0)
}
func TestReadSeekHistoryKeepsTheChildScope(t *testing.T) {
	t.Parallel()
	e := activityEnv(t)
	e.gw.SetCapabilities(seekCapability)
	e.gw.AddChildRows("s1", subA, map[string]any{kRole: roleUser, kText: goalRead}, map[string]any{kRole: roleAssistant, kText: loadReply})
	c := client(t)
	login(t, e, c)
	key := rowKey(roleAssistant, loadReply, 2)
	for _, tc := range []struct {
		child string
		found bool
	}{{subA, true}, {"unknown-child", false}} {
		before := transcriptCalls(e)
		u := e.url + activityBase + "/history?subagent=" + tc.child + "&around=" + key + "&before=0&after=0"
		var got historyJSON
		if status := apiJSON(t, c, http.MethodGet, u, "", nil, &got); status != http.StatusOK || got.Found != tc.found {
			t.Errorf("child %q: %d %+v", tc.child, status, got)
		}
		checkTranscriptCalls(t, e, before, 1)
		if tc.found && (!sameIDs(got.ids(), 2) || got.Key != key || !got.HasBefore || got.HasAfter) {
			t.Errorf("child window: %+v", got)
		}
		if !tc.found && (len(got.Rows) != 0 || got.Key != "" || got.HasBefore || got.HasAfter) {
			t.Errorf("unknown child is not empty: %+v", got)
		}
	}
}
func projectedSeekFixture(t *testing.T) (*hubEnv, *http.Client) {
	t.Helper()
	e := setup(t)
	e.gw.SetCapabilities(seekCapability)
	e.gw.AddSession(&gatewaytest.Session{ID: seekSession, Messages: []map[string]any{
		{kRole: roleAssistant, kText: loadReply, keyRowID: 1},
		{keyRowKind: rowKindCompaction, kRole: roleSystem, kText: "handoff", keyRowID: 99},
		{kRole: roleAssistant, kText: loadReply, keyRowID: 7},
		{kRole: roleAssistant, kText: loadReply, keyRowID: 101},
	}})
	c := client(t)
	login(t, e, c)
	return e, c
}

func TestReadSeekPreservesProjectedOrderForHistory(t *testing.T) {
	t.Parallel()
	e, c := projectedSeekFixture(t)
	for _, tc := range []struct {
		mode, key string
		neighbor  int64
	}{
		{qAfter, rowKey(roleSystem, "handoff", 99), 7},
		{qBefore, rowKey(roleAssistant, loadReply, 7), 99},
	} {
		var h historyJSON
		u := e.url + "/api/sessions/pc/s2/history?" + tc.mode + "=" + tc.key + "&limit=1"
		if status := apiJSON(t, c, http.MethodGet, u, "", nil, &h); status != http.StatusOK || !h.Found ||
			h.Key != tc.key || !sameIDs(h.ids(), tc.neighbor) || !h.HasBefore || !h.HasAfter {
			t.Errorf("projected neighbor %s: %d %+v", tc.mode, status, h)
		}
	}
}

func TestReadSeekPreservesProjectedOrderForOpening(t *testing.T) {
	t.Parallel()
	e, c := projectedSeekFixture(t)
	if moved, err := e.store.AdvanceRead(t.Context(), userAlice, "pc", seekSession, testReadKey(1), true); err != nil || !moved {
		t.Fatalf("seed: %v %v", moved, err)
	}
	var got struct {
		readJSON
		Window *historyJSON `json:"window"`
	}
	u := e.url + "/api/sessions/pc/s2/read?window=1"
	status := apiJSON(t, c, http.MethodGet, u, "", nil, &got)
	want := rowKey(roleAssistant, loadReply, 7)
	if h := got.Window; status != http.StatusOK || got.NextKey != want || h == nil || !h.Found || h.Key != want ||
		!sameIDs(h.ids(), 1, 99, 7, 101) || h.HasBefore || h.HasAfter {
		t.Fatalf("projected opening: %d %+v window=%+v", status, got.readJSON, h)
	}
}
