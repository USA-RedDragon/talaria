package web_test

import (
	"net/http"
	"net/url"
	"strconv"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

type historyJSON struct {
	Rows []struct {
		RowID int64  `json:"row_id"`
		Key   string `json:"key"`
	} `json:"rows"`
	HasBefore bool   `json:"has_before"`
	HasAfter  bool   `json:"has_after"`
	Key       string `json:"key"`
	Found     bool   `json:"found"`
}

func (h historyJSON) ids() []int64 {
	out := make([]int64, 0, len(h.Rows))
	for _, r := range h.Rows {
		out = append(out, r.RowID)
	}
	return out
}

func sameIDs(got []int64, want ...int64) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range want {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestHistoryKeysetAroundAndForward(t *testing.T) {
	t.Parallel()
	e := setup(t)
	var msgs []map[string]any
	for i := 1; i <= 6; i++ {
		role, text := roleUser, "q"+strconv.Itoa(i)
		if i%2 == 0 {
			role = roleAssistant
		}
		msgs = append(msgs, map[string]any{kRole: role, keyText: text})
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "s2", Title: titleSecond, Live: true, StartedAt: 50, Messages: msgs})
	c := client(t)
	login(t, e, c)
	base := e.url + "/api/sessions/pc/s2/history"
	k := func(i int64) string {
		role := roleUser
		if i%2 == 0 {
			role = roleAssistant
		}
		return rowKey(role, "q"+strconv.FormatInt(i, 10), i)
	}
	get := func(q url.Values) (int, historyJSON) {
		var h historyJSON
		s := apiJSON(t, c, http.MethodGet, base+"?"+q.Encode(), "", nil, &h)
		return s, h
	}

	s, h := get(url.Values{qAround: {k(3)}, qBefore: {"1"}, qAfter: {"1"}})
	if s != http.StatusOK || !sameIDs(h.ids(), 2, 3, 4) || !h.HasBefore || !h.HasAfter || !h.Found || h.Key != k(3) || h.Rows[1].Key != k(3) {
		t.Fatalf("around = %d %+v", s, h)
	}
	s, h = get(url.Values{qAfter: {k(4)}, "limit": {"10"}})
	if s != http.StatusOK || !sameIDs(h.ids(), 5, 6) || h.HasAfter || !h.HasBefore {
		t.Fatalf("after = %d %+v", s, h)
	}
	s, h = get(url.Values{qBefore: {k(3)}, "limit": {"1"}})
	if s != http.StatusOK || !sameIDs(h.ids(), 2) || !h.HasBefore || !h.HasAfter {
		t.Fatalf("before = %d %+v", s, h)
	}
	s, h = get(url.Values{qAround: {"3.deadbeef"}, qBefore: {"1"}, qAfter: {"1"}})
	if s != http.StatusOK || h.Found || len(h.Rows) == 0 {
		t.Fatalf("vanished key = %d %+v", s, h)
	}
	if s, _ = get(url.Values{qAround: {"nope"}}); s != http.StatusBadRequest {
		t.Fatalf("bad key = %d", s)
	}
	if s, _ = get(url.Values{}); s != http.StatusBadRequest {
		t.Fatalf("no anchor = %d", s)
	}
}

func TestHistoryReachesEveryResolvableReadKey(t *testing.T) {
	t.Parallel()
	e := setup(t)
	msgs := make([]map[string]any, 10100)
	for i := range msgs {
		msgs[i] = map[string]any{kRole: roleAssistant, keyText: "reply"}
	}
	e.gw.AddSession(&gatewaytest.Session{ID: "s2", Title: titleSecond, StartedAt: 50, Messages: msgs})
	c := client(t)
	login(t, e, c)
	var h historyJSON
	key := rowKey(roleAssistant, "reply", 3)
	u := e.url + "/api/sessions/pc/s2/history?around=" + key + "&before=1&after=1"
	if status := apiJSON(t, c, http.MethodGet, u, "", nil, &h); status != http.StatusOK || !h.Found || !sameIDs(h.ids(), 2, 3, 4) {
		t.Fatalf("deep key = %d %v %v", status, h.Found, h.ids())
	}
}

// Query names of /history.
const (
	qAround = "around"
	qBefore = "before"
	qAfter  = "after"
)
