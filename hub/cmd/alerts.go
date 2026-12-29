package cmd

import (
	"context"
	"log/slog"

	"github.com/USA-RedDragon/talaria/hub/internal/alertauth"
	"github.com/USA-RedDragon/talaria/hub/internal/alerts"
	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/leader"
	"github.com/USA-RedDragon/talaria/hub/internal/server"
	"github.com/USA-RedDragon/talaria/hub/internal/service"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/prometheus/client_golang/prometheus"
)

func newAlerts(cfg *config.Config, st *store.Store, svc *service.Service, reg prometheus.Registerer) *alerts.Broker {
	if !cfg.HTTP.Alerts.Enabled {
		return nil
	}
	return alerts.New(st, cfg.Backends, svc, reg)
}

func startAlerts(ctx context.Context, cfg config.Alerts, st *store.Store, srv *server.Server, broker *alerts.Broker) {
	if broker == nil {
		return
	}
	reviewer := alertauth.New(cfg.Identities)
	srv.Alerts(broker.Handler(reviewer.Check))
	go leader.Run(ctx, tryLock(st, leader.Key("alerts")), notifyRetry, slog.Default().With("component", "alerts"), broker.Run)
}
