package alerts_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/alerts"
	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/prometheus/client_golang/prometheus"
)

func TestPrivateSubscription(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Unix(1800000000, 0)
	st.SetClock(func() time.Time { return now })
	be := config.Backend{ID: "personal", Devices: true, Users: []string{"owner"}}
	makeBroker := func(b config.Backend) *alerts.Broker {
		return alerts.New(st, []config.Backend{b}, nil, prometheus.NewRegistry())
	}
	const session = "sample-chat"
	b := makeBroker(be)
	if _, err := b.Tool(ctx, be.ID, session, alerts.Subscribe, json.RawMessage(`{"matchers":"{}"}`)); err != nil {
		t.Fatal(err)
	}
	handler := b.Handler(func(*http.Request) int { return 0 })
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodPost, "/internal/alerts/v1", strings.NewReader(`{"version":"4","status":"firing","alerts":[{"status":"firing","labels":{},"fingerprint":"abc","startsAt":"2026-01-01T10:00:00Z"}]}`)))
	if w.Code != http.StatusAccepted {
		t.Fatal(w.Code)
	}
	now = now.Add(time.Minute)
	other := be
	const second = "second"
	other.Users = []string{second}
	changed := makeBroker(other)
	listed, err := changed.Tool(ctx, be.ID, session, alerts.List, nil)
	subs, ok := listed.([]store.AlertSubscription)
	if err != nil || !ok || len(subs) != 0 {
		t.Fatalf("foreign subscriptions: %v %v", listed, err)
	}
	if ok, err := changed.Dispatch(ctx); err != nil || !ok {
		t.Fatalf("ownership transition %v %v", ok, err)
	}
	if err := st.CreateAccount(ctx, store.Account{Name: second, Backends: []string{be.ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Tool(ctx, be.ID, session, alerts.List, nil); !errors.Is(err, alerts.ErrPrivate) {
		t.Fatalf("additional grant: %v", err)
	}
	for _, shared := range []config.Backend{{ID: be.ID, Devices: true, Users: be.Users, Everyone: true}, {ID: be.ID, Devices: true, Users: be.Users, Groups: []string{"staff"}}, {ID: be.ID, Devices: true, Users: []string{"owner", second}}} {
		if _, err := makeBroker(shared).Tool(ctx, be.ID, session, alerts.List, nil); !errors.Is(err, alerts.ErrPrivate) {
			t.Fatalf("shared chat: %v", err)
		}
	}
}
