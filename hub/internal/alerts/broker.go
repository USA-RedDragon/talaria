package alerts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/config"
	"github.com/USA-RedDragon/talaria/hub/internal/store"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

const (
	Subscribe   = "alert_subscribe"
	Unsubscribe = "alert_unsubscribe"
	List        = "alert_subscriptions"
)

type Sender interface {
	SubmitAlert(context.Context, string, string, string, string, bool) error
}

type Broker struct {
	st                                       *store.Store
	owners                                   map[string]string
	sender                                   Sender
	groups, received, failed, matches, drops prometheus.Counter
	delivered                                *prometheus.CounterVec
}

func New(st *store.Store, backends []config.Backend, sender Sender, reg prometheus.Registerer) *Broker {
	b := &Broker{st: st, owners: map[string]string{}, sender: sender}
	for _, be := range backends {
		if be.Devices && !be.Everyone && len(be.Users) == 1 && len(be.Groups) == 0 && (be.AgentMessages == nil || *be.AgentMessages) {
			b.owners[be.ID] = be.Users[0]
		}
	}
	f := promauto.With(reg)
	counter := func(name, help string) prometheus.Counter {
		return f.NewCounter(prometheus.CounterOpts{Name: "hermes_hub_alert_" + name + "_total", Help: help})
	}
	b.groups = counter("groups", "Validated webhook groups received.")
	b.received = counter("alerts", "Alerts received in validated groups.")
	b.failed = counter("auth_failures", "Rejected alert webhook credentials.")
	b.matches = counter("matches", "Alert and subscription pairs matched before deduplication.")
	b.drops = counter("dedup_drops", "Repeated alert transitions dropped.")
	b.delivered = f.NewCounterVec(prometheus.CounterOpts{Name: "hermes_hub_alert_deliveries_total", Help: "Merged notices admitted by delivery mode."}, []string{"mode"})
	return b
}

var ErrPrivate = errors.New("alerts require a private, single-owner chat")

func (b *Broker) private(ctx context.Context, c store.AlertChat) error {
	if c.Owner == "" || b.owners[c.Backend] != c.Owner || c.Session == "" {
		return ErrPrivate
	}
	ok, err := b.st.AlertPrivate(ctx, c)
	if err != nil {
		return err
	}
	if !ok {
		return ErrPrivate
	}
	return nil
}

type InputError struct{ Message string }

func (e *InputError) Error() string { return e.Message }

func (b *Broker) Tool(ctx context.Context, backend, session, op string, args json.RawMessage) (any, error) {
	c := store.AlertChat{Owner: b.owners[backend], Backend: backend, Session: session}
	if err := b.private(ctx, c); err != nil {
		return nil, err
	}
	switch op {
	case List:
		return b.st.AlertSubscriptions(ctx, c)
	case Unsubscribe:
		var req struct {
			ID string `json:"id"`
		}
		if json.Unmarshal(args, &req) != nil || req.ID == "" {
			return nil, &InputError{"provide a subscription id"}
		}
		ok, err := b.st.UnsubscribeAlerts(ctx, c, req.ID)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, &InputError{"subscription not found in this chat"}
		}
		return map[string]bool{"removed": true}, nil
	case Subscribe:
		return b.subscribe(ctx, c, args)
	default:
		return nil, &InputError{"unknown alert operation"}
	}
}

func (b *Broker) subscribe(ctx context.Context, c store.AlertChat, args json.RawMessage) (any, error) {
	var a store.AlertSubscription
	if json.Unmarshal(args, &a) != nil || len(a.Name) > 128 || len(a.Matchers) > 4096 {
		return nil, &InputError{"invalid subscription; use at most 128 bytes for name and 4096 for matchers"}
	}
	if a.Delivery == "" {
		a.Delivery = store.AlertWake
	}
	if a.Delivery != store.AlertWake && a.Delivery != store.AlertQueue {
		return nil, &InputError{"delivery must be wake or queue"}
	}
	if _, err := Parse(a.Matchers, a.MinSeverity); err != nil {
		return nil, &InputError{err.Error()}
	}
	return b.st.SubscribeAlerts(ctx, c, a)
}

func (b *Broker) Handler(check func(*http.Request) int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code := check(r); code != 0 {
			b.failed.Inc()
			http.Error(w, http.StatusText(code), code)
			return
		}
		g, err := Decode(http.MaxBytesReader(w, r.Body, 16<<20))
		if err != nil {
			http.Error(w, "invalid Alertmanager v4 webhook", http.StatusBadRequest)
			return
		}
		b.groups.Inc()
		b.received.Add(float64(len(g.Alerts)))
		if err = b.enqueue(r.Context(), g); err != nil {
			slog.Error("queue alerts", "error", err)
			http.Error(w, "could not queue alerts", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusAccepted)
	})
}

func (b *Broker) enqueue(ctx context.Context, g Group) error {
	subs, err := b.st.AlertTargets(ctx)
	if err != nil {
		return err
	}
	var events []store.AlertEvent
	for _, sub := range subs {
		if err := b.private(ctx, sub.Chat); errors.Is(err, ErrPrivate) {
			continue
		} else if err != nil {
			return err
		}
		m, err := Parse(sub.Matchers, sub.MinSeverity)
		if err != nil {
			return err
		}
		for _, a := range g.Alerts {
			if !m.Matches(a.Labels) {
				continue
			}
			payload, err := json.Marshal(a)
			if err != nil {
				return err
			}
			key := fmt.Sprintf("%q:%s:%s", a.Fingerprint, a.Status, a.StartsAt.UTC().Format(time.RFC3339Nano))
			events = append(events, store.AlertEvent{Subscription: sub.ID, Key: key, Payload: string(payload)})
		}
	}
	n, err := b.st.EnqueueAlerts(ctx, events)
	if err != nil {
		return err
	}
	b.matches.Add(float64(len(events)))
	b.drops.Add(float64(len(events) - n))
	return nil
}

func (b *Broker) Dispatch(ctx context.Context) (bool, error) {
	batch, ok, err := b.st.ClaimAlerts(ctx)
	if !ok || err != nil {
		return false, err
	}
	c := batch.Chat
	if err := b.private(ctx, c); errors.Is(err, ErrPrivate) {
		return true, b.st.CompleteAlerts(ctx, batch.ID)
	} else if err != nil {
		return false, err
	}
	items := make([]Alert, len(batch.Payloads))
	for i, p := range batch.Payloads {
		if err = json.Unmarshal([]byte(p), &items[i]); err != nil {
			return false, err
		}
	}
	sendCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err = b.sender.SubmitAlert(sendCtx, c.Backend, c.Session, batch.ID, Format(items), batch.Mode == store.AlertWake); err != nil {
		return false, err
	}
	if err = b.st.CompleteAlerts(ctx, batch.ID); err != nil {
		return false, err
	}
	b.delivered.WithLabelValues(batch.Mode).Inc()
	return true, nil
}

func (b *Broker) Run(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for ctx.Err() == nil {
				ok, err := b.Dispatch(ctx)
				if err != nil {
					slog.Warn("deliver alert notice", "error", err)
				}
				if !ok {
					break
				}
			}
		}
	}
}
