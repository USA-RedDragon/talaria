package web_test

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
)

func TestReadQueueColdListAndHistory(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.gw.AddSession(&gatewaytest.Session{ID: "s2", Title: titleSecond, StartedAt: 50, Messages: []map[string]any{
		{kRole: roleUser, keyText: "question"}, {kRole: roleAssistant, keyText: "answer"}, {kRole: roleUser, keyText: "follow-up question"},
	}})
	c := client(t)
	login(t, e, c)
	e.gw.FillReadQueue(gateway.MethodSessionList, 2)
	var rows []struct {
		ID, Title string
		Live      bool
	}
	status := apiJSON(t, c, http.MethodGet, e.url+"/api/sessions", "", nil, &rows)
	if status != http.StatusOK || len(rows) != 2 || rows[0].ID != "s1" || rows[0].Title != titleFirst || !rows[0].Live ||
		rows[1].ID != "s2" || rows[1].Title != titleSecond || rows[1].Live {
		t.Errorf("cold list: HTTP %d rows=%+v", status, rows)
	}
	e.gw.FillReadQueue(gateway.MethodTranscript, 2)
	var h historyJSON
	key := rowKey(roleAssistant, "answer", 2)
	status = apiJSON(t, c, http.MethodGet, e.url+"/api/sessions/pc/s2/history?around="+url.QueryEscape(key), "", nil, &h)
	if status != http.StatusOK || !sameIDs(h.ids(), 1, 2, 3) || !h.Found || h.Rows[1].Key != key {
		t.Errorf("history: HTTP %d page=%+v", status, h)
	}
	if n := e.gw.Opened(); n != 1 {
		t.Errorf("opened %d gateway connections, want one", n)
	}
}
