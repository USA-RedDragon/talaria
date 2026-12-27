package server_test

import (
	"io"
	"net"
	"net/http"
	"strconv"
	"testing"

	"github.com/USA-RedDragon/configulator/v2"
	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/server"
	"github.com/prometheus/client_golang/prometheus"
)

func freePort(t *testing.T) uint16 {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, p, err := net.SplitHostPort(l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.ParseUint(p, 10, 16)
	if err != nil {
		t.Fatal(err)
	}
	return uint16(port)
}

func TestAlertsListener(t *testing.T) {
	t.Parallel()
	cfg, err := configulator.New(config.ConfigSchema()).Default()
	if err != nil {
		t.Fatal(err)
	}
	a := cfg.HTTP.Alerts
	if a.Enabled || a.Port != 8082 || len(a.Identities) != 1 || a.Identities[0] != "system:serviceaccount:monitoring:metrics-actioner" {
		t.Fatalf("defaults: %+v", a)
	}
	cfg.HTTP.IPV4Host = "127.0.0.1"
	cfg.HTTP.IPV6Host = "::1"
	cfg.HTTP.Port = freePort(t)
	cfg.HTTP.Alerts.Enabled = true
	cfg.HTTP.Alerts.Port = freePort(t)
	cfg.HTTP.Metrics.Enabled = true
	cfg.HTTP.Metrics.Port = freePort(t)
	svc := server.New(&cfg.HTTP, http.NotFoundHandler(), prometheus.NewRegistry())
	svc.Alerts(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) }))
	if err := svc.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc.Stop(t.Context()) }()
	for port, want := range map[uint16]int{cfg.HTTP.Port: 404, cfg.HTTP.Metrics.Port: 404, cfg.HTTP.Alerts.Port: 202} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://127.0.0.1:"+strconv.Itoa(int(port))+"/internal/alerts/v1", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("port %d: %d", port, res.StatusCode)
		}
	}
}
