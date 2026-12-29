package web_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway"
	"github.com/USA-RedDragon/talaria/hub/internal/gateway/gatewaytest"
	"github.com/USA-RedDragon/talaria/hub/internal/server"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/USA-RedDragon/talaria/hub/internal/web"
	"github.com/prometheus/client_golang/prometheus"
)

func TestServedReadPositionMetrics(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                   string
		putPages, historyPages int
		seek                   bool
	}{{"paging", 1, 2, false}, {"seek", 2, 1, true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := prometheus.NewRegistry()
			e := setupWith(t, func(_ *config.Config, opts *web.Options, _ *store.Store) { opts.Metrics = reg })
			if tc.seek {
				e.gw.SetCapabilities(seekCapability)
			}
			e.gw.AddSession(&gatewaytest.Session{ID: seekSession, Messages: []map[string]any{
				{kRole: roleAssistant, kText: loadReply}, {kRole: roleAssistant, kText: loadReply},
			}})
			if _, err := e.store.AdvanceRead(t.Context(), userAlice, "pc", seekSession, testReadKey(1), false); err != nil {
				t.Fatal(err)
			}
			base, metricsURL := startReadMetricsServer(t, e, reg)
			c := client(t)
			m := login(t, e, c)
			checkReadHistogram(t, c, metricsURL, http.MethodGet, "key", "saved", 0, 0)
			checkReadHistogram(t, c, metricsURL, http.MethodPut, "key", "saved", 0, 0)
			checkReadHistogram(t, c, metricsURL, http.MethodGet, "anchor", "found", 0, 0)
			path := base + "/api/sessions/pc/" + seekSession
			var got readJSON
			key := rowKey(roleAssistant, loadReply, 2)
			if status := apiJSON(t, c, http.MethodGet, path+"/read?window=1", "", nil, &got); status != http.StatusOK || got.NextKey != key {
				t.Fatalf("GET read: %d %+v", status, got)
			}
			if status := putRead(t, c, path+"/read", m.CSRF, map[string]string{fieldKey: key}, &got); status != http.StatusOK || got.Key != key || got.Accepted == nil || !*got.Accepted {
				t.Fatalf("PUT read: %d %+v", status, got)
			}
			const anchored = "anchored-history"
			rows := make([]map[string]any, gateway.MaxTranscriptPage+2)
			for i := range rows {
				rows[i] = map[string]any{kRole: roleAssistant, kText: loadReply}
			}
			e.gw.AddSession(&gatewaytest.Session{ID: anchored, Messages: rows})
			var window historyJSON
			if status := apiJSON(t, c, http.MethodGet, base+"/api/sessions/pc/"+anchored+"/history?around="+key, "", nil, &window); status != http.StatusOK || !window.Found {
				t.Fatalf("GET history: %d %+v", status, window)
			}
			checkReadHistogram(t, c, metricsURL, http.MethodGet, "key", "saved", 1, 1)
			checkReadHistogram(t, c, metricsURL, http.MethodPut, "key", "saved", 1, tc.putPages)
			checkReadHistogram(t, c, metricsURL, http.MethodGet, "anchor", "found", 1, tc.historyPages)
		})
	}
}

func startReadMetricsServer(t *testing.T, e *hubEnv, reg *prometheus.Registry) (string, string) {
	t.Helper()
	ports := readMetricsPorts(t)
	cfg := config.HTTP{IPV4Host: "127.0.0.1", IPV6Host: net.IPv6loopback.String(), Port: ports[0],
		Metrics: config.Metrics{Enabled: true, IPV4Host: "127.0.0.1", IPV6Host: net.IPv6loopback.String(), Port: ports[1]}}
	srv := server.New(&cfg, e.ui.Handler(), reg)
	if err := srv.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), time.Second)
		defer cancel()
		if err := srv.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	return fmt.Sprintf("http://127.0.0.1:%d", cfg.Port), fmt.Sprintf("http://127.0.0.1:%d/metrics", cfg.Metrics.Port)
}

func readMetricsPorts(t *testing.T) [2]uint16 {
	t.Helper()
	var lc net.ListenConfig
	var ports [2]uint16
	for i := range ports {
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
		ports[i] = uint16(port)
	}
	return ports
}

func checkReadHistogram(t *testing.T, c *http.Client, u, method, marker, outcome string, count, pages int) {
	t.Helper()
	resp, text := get(t, c, u)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("scrape: %d", resp.StatusCode)
	}
	labels := fmt.Sprintf("marker=%q,method=%q,outcome=%q", marker, method, outcome)
	want := []string{
		"# TYPE hermes_hub_read_pages histogram",
		fmt.Sprintf("hermes_hub_read_pages_count{%s} %d", labels, count),
		fmt.Sprintf("hermes_hub_read_pages_sum{%s} %d", labels, pages),
		fmt.Sprintf("hermes_hub_read_pages_bucket{%s,le=%q} %d", labels, strconv.Itoa(pages), count),
	}
	if pages > 0 {
		want = append(want, fmt.Sprintf("hermes_hub_read_pages_bucket{%s,le=%q} 0", labels, strconv.Itoa(pages-1)))
	}
	lines := strings.Split(text, "\n")
	for _, line := range want {
		if !slices.Contains(lines, line) {
			t.Errorf("metrics missing %s", line)
		}
	}
}
