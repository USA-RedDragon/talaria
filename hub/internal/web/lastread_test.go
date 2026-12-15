package web_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/readpos"
)

type readJSON struct {
	BackendID string `json:"backend_id"`
	SessionID string `json:"session_id"`
	Key       string `json:"key"`
	RowID     int64  `json:"row_id"`
	NextKey   string `json:"next_key"`
	State     string `json:"state"`
	Unread    bool   `json:"unread"`
	ClientID  string `json:"client_id"`
	Accepted  *bool  `json:"accepted"`
	Reason    string `json:"reason"`
}

func rowKey(role, text string, id int64) string {
	return strconv.FormatInt(id, 10) + "." + readpos.Hash(role, text, id)
}

func TestLastReadPutGet(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.gw.AddSession(&gatewaytest.Session{ID: "s2", Title: "Two", Live: true, StartedAt: 50, Messages: []map[string]any{
		{kRole: roleUser, keyText: "q1"}, {kRole: roleAssistant, keyText: "a1"},
		{kRole: roleUser, keyText: "q2"}, {kRole: roleAssistant, keyText: "a2"}}})
	c := client(t)
	m := login(t, e, c)
	u := e.url + "/api/sessions/pc/s2/read"

	var got readJSON
	if s := apiJSON(t, c, http.MethodGet, u, "", nil, &got); s != http.StatusOK || got.Key != "" || got.NextKey != "" || got.BackendID != "pc" || got.SessionID != "s2" {
		t.Fatalf("first get = %d %+v", s, got)
	}
	k2 := rowKey(roleAssistant, "a1", 2)
	got = readJSON{}
	if s := putRead(t, c, http.MethodPut, u, m.CSRF, map[string]string{"key": k2, "client_id": "tab-1"}, &got); s != http.StatusOK ||
		got.Accepted == nil || !*got.Accepted || got.Key != k2 || got.NextKey != rowKey(roleAssistant, "a2", 4) || got.ClientID != "tab-1" || got.State != "saved" || !got.Unread {
		t.Fatalf("put = %d %+v", s, got)
	}
	got = readJSON{}
	if s := apiJSON(t, c, http.MethodGet, u, "", nil, &got); s != http.StatusOK || got.Key != k2 || got.NextKey != rowKey(roleAssistant, "a2", 4) {
		t.Fatalf("get after put = %d %+v", s, got)
	}
	got = readJSON{}
	if s := putRead(t, c, http.MethodPut, u, m.CSRF, map[string]string{"key": "1." + readpos.Hash(roleUser, "q1", 1)}, &got); s != http.StatusOK ||
		got.Accepted == nil || *got.Accepted || got.Reason != "stale" || got.Key != k2 {
		t.Fatalf("backward put = %d %+v", s, got)
	}
	got = readJSON{}
	if s := putRead(t, c, http.MethodPut, u, m.CSRF, map[string]string{"key": "4.deadbeef"}, &got); s != http.StatusOK ||
		got.Accepted == nil || *got.Accepted || got.Reason != "history" || got.Key != k2 {
		t.Fatalf("wrong-hash put = %d %+v", s, got)
	}
	got = readJSON{}
	if s := putRead(t, c, http.MethodPut, u, m.CSRF, map[string]any{"unread": true}, &got); s != http.StatusOK || !got.Unread || got.Key != k2 {
		t.Fatalf("mark unread = %d %+v", s, got)
	}
	got = readJSON{}
	if s := putRead(t, c, http.MethodPut, u, m.CSRF, map[string]any{"mark": "read"}, &got); s != http.StatusOK || got.Unread || got.Key != rowKey(roleAssistant, "a2", 4) || got.NextKey != "" {
		t.Fatalf("mark read = %d %+v", s, got)
	}
	if s := putRead(t, c, http.MethodPut, u, m.CSRF, map[string]string{"key": "bogus"}, nil); s != http.StatusBadRequest {
		t.Fatalf("bad key = %d", s)
	}
}

// putRead sends body with method (PUT) and decodes a 2xx answer into out.
func putRead(t *testing.T, c *http.Client, method, u, csrf string, body, out any) int {
	t.Helper()
	b, _ := json.Marshal(body)
	req, _ := http.NewRequestWithContext(context.Background(), method, u, strings.NewReader(string(b)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", csrf)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode < 300 {
		if err := json.Unmarshal(rb, out); err != nil {
			t.Fatalf("%s %s: %v in %s", method, u, err, rb)
		}
	}
	return resp.StatusCode
}
