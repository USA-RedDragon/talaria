package service_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/alerts"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/prometheus/client_golang/prometheus"
)

const alertWebhook = `{"version":"4","receiver":"webhook","status":"firing","truncatedAlerts":0,"groupKey":"{}:{job=\"example\"}","groupLabels":{"job":"example"},"commonLabels":{"job":"example"},"commonAnnotations":{},"externalURL":"https://monitor.example.org","alerts":[
 {"status":"firing","labels":{"alertname":"DiskFull","job":"example","severity":"critical"},"annotations":{"summary":"Disk low","description":"Clean space"},"startsAt":"2026-01-01T10:00:00Z","endsAt":"0001-01-01T00:00:00Z","generatorURL":"https://example.org/query","fingerprint":"cafe012345678901"},
 {"status":"resolved","labels":{"alertname":"DiskFull","job":"example","severity":"warning"},"annotations":{"summary":"Recovered"},"startsAt":"2026-01-01T10:00:00Z","endsAt":"2026-01-01T10:02:00Z","fingerprint":"cafe012345678901"},
 {"status":"firing","labels":{"alertname":"Ignored","job":"example","severity":"info"},"annotations":{},"startsAt":"2026-01-01T10:00:00Z","endsAt":"0001-01-01T00:00:00Z","fingerprint":"cafe012345678902"}]}`

func TestAlertWebhookToChat(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := setup(t, service.Options{})
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "alerts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Unix(1800000000, 0)
	st.SetClock(func() time.Time { return now })
	e.cfg.Backends[0].Devices = true
	e.cfg.Backends[1].Groups = nil
	e.cfg.Backends[1].Users = []string{userBob}
	e.cfg.Backends[1].Devices = true
	reg := prometheus.NewRegistry()
	broker := alerts.New(st, e.cfg.Backends, e.svc, reg)
	handler := broker.Handler(func(r *http.Request) int {
		if r.Header.Get("Authorization") != "Bearer example" {
			return http.StatusUnauthorized
		}
		return 0
	})
	if _, err := broker.Tool(ctx, backendPC, sLive, "alert_subscribe", json.RawMessage(`{"matchers":"{}","min_severity":"warning"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.Tool(ctx, backendHome, "w-1", "alert_subscribe", json.RawMessage(`{"matchers":"alertname=Unused"}`)); err != nil {
		t.Fatal(err)
	}
	post := func(payload string, authorized bool, want int) {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/internal/alerts/v1", strings.NewReader(payload))
		if authorized {
			r.Header.Set("Authorization", "Bearer example")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
	}
	post(alertWebhook, false, 401)
	post(`{}`, true, 400)
	post(alertWebhook, true, 202)
	post(alertWebhook, true, 202)
	now = now.Add(59 * time.Second)
	if ok, err := broker.Dispatch(ctx); err != nil || ok {
		t.Fatalf("early: %v %v", ok, err)
	}
	now = now.Add(time.Second)
	if ok, err := broker.Dispatch(ctx); err != nil || !ok {
		t.Fatalf("delivery: %v %v", ok, err)
	}
	post(alertWebhook, true, 202)
	now = now.Add(time.Minute)
	if ok, err := broker.Dispatch(ctx); err != nil || ok {
		t.Fatalf("duplicate: %v %v", ok, err)
	}
	s, _ := e.gw.Session(sLive)
	if len(s.Messages) < 2 || e.gw.Submits() != 1 || e.gw2.Submits() != 0 {
		t.Fatalf("messages %v, other submits %d", s.Messages, e.gw2.Submits())
	}
	row := s.Messages[1]
	body, _ := row[kText].(string)
	meta, err := json.Marshal(row["display_metadata"])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(meta), `"by":"hermes"`) || !strings.Contains(string(meta), "alert_notice") || !strings.Contains(body, "Disk low") || !strings.Contains(body, "Recovered") || strings.Contains(body, "Ignored") {
		t.Fatalf("notice %s %s", meta, body)
	}
}
