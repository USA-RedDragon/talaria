package models

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/device"
)

const openRouterBalancePath = "/api/model/openrouter/balance"

type openRouterBalance struct {
	Provider          string    `json:"provider"`
	BalanceUSD        *float64  `json:"balance_usd"`
	BoughtUSD         *float64  `json:"bought_usd"`
	SpentWeekUSD      *float64  `json:"spent_week_usd"`
	SpentDayUSD       *float64  `json:"spent_day_usd"`
	KeyLimitRemaining *float64  `json:"key_limit_remaining_usd"`
	ObservedAt        time.Time `json:"observed_at"`
}

type openRouterBalances struct {
	mu sync.Mutex
	by map[string]*openRouterBalanceEntry
}

type openRouterBalanceEntry struct {
	mu   sync.Mutex
	at   time.Time
	data *openRouterBalance
}

func (c *openRouterBalances) entry(backend string) *openRouterBalanceEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.by == nil {
		c.by = make(map[string]*openRouterBalanceEntry)
	}
	if c.by[backend] == nil {
		c.by[backend] = &openRouterBalanceEntry{}
	}
	return c.by[backend]
}

func (s *Service) openRouterBalance(ctx context.Context, r device.Requester, backend string) (json.RawMessage, error) {
	e := s.balances.entry(backend)
	e.mu.Lock()
	defer e.mu.Unlock()
	if time.Since(e.at) >= time.Minute {
		e.data = s.readOpenRouterBalance(ctx, r)
		e.at = time.Now()
	}
	return json.Marshal(e.data)
}

func (s *Service) readOpenRouterBalance(ctx context.Context, r device.Requester) *openRouterBalance {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 26*time.Second)
	defer cancel()
	data, err := s.call(ctx, r, true, http.MethodGet, openRouterBalancePath, nil)
	if err != nil {
		return nil
	}
	var out openRouterBalance
	if json.Unmarshal(data, &out) != nil || out.Provider != "openrouter" || out.ObservedAt.IsZero() ||
		out.BalanceUSD == nil || out.BoughtUSD == nil || out.SpentWeekUSD == nil || out.SpentDayUSD == nil {
		return nil
	}
	return &out
}
