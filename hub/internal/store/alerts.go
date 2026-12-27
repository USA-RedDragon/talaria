package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	AlertMergeWindow = time.Minute
	AlertWakeLimit   = 3
	AlertWakeWindow  = 10 * time.Minute
	AlertWake        = "wake"
	AlertQueue       = "queue"
)

func alertSchema() []string {
	return []string{
		`CREATE TABLE alert_subscriptions (id TEXT PRIMARY KEY, owner TEXT NOT NULL, backend_id TEXT NOT NULL, session_id TEXT NOT NULL,
 matchers TEXT NOT NULL, min_severity TEXT NOT NULL, delivery TEXT NOT NULL, name TEXT NOT NULL)`,
		`CREATE INDEX alert_chats ON alert_subscriptions(owner,backend_id,session_id)`,
		`CREATE TABLE alert_batches (id TEXT PRIMARY KEY, subscription TEXT NOT NULL REFERENCES alert_subscriptions(id) ON DELETE CASCADE,
 due BIGINT NOT NULL, retry BIGINT NOT NULL DEFAULT 0, mode TEXT NOT NULL DEFAULT '')`,
		`CREATE INDEX alert_due ON alert_batches(due,retry)`,
		`CREATE TABLE alert_events (subscription TEXT NOT NULL REFERENCES alert_subscriptions(id) ON DELETE CASCADE,
 event_key TEXT NOT NULL, batch TEXT NOT NULL, payload TEXT NOT NULL, PRIMARY KEY(subscription,event_key))`,
		`CREATE INDEX alert_batch_events ON alert_events(batch) WHERE batch <> ''`,
		`CREATE TABLE alert_wakes (owner TEXT NOT NULL, backend_id TEXT NOT NULL, session_id TEXT NOT NULL, at BIGINT NOT NULL)`,
		`CREATE INDEX alert_wake_time ON alert_wakes(at)`,
	}
}

type AlertChat struct{ Owner, Backend, Session string }
type AlertSubscription struct {
	ID          string    `json:"id"`
	Matchers    string    `json:"matchers"`
	MinSeverity string    `json:"min_severity,omitempty"`
	Delivery    string    `json:"delivery"`
	Name        string    `json:"name,omitempty"`
	Chat        AlertChat `json:"-"`
}
type AlertEvent struct{ Subscription, Key, Payload string }
type AlertBatch struct {
	ID, Mode string
	Chat     AlertChat
	Payloads []string
}

func (s *Store) AlertPrivate(ctx context.Context, c AlertChat) (bool, error) {
	var shared bool
	err := s.row(ctx, `SELECT EXISTS(SELECT 1 FROM account_backends WHERE backend_id=? AND name<>?)`, c.Backend, c.Owner).Scan(&shared)
	return !shared, err
}

func (s *Store) SubscribeAlerts(ctx context.Context, c AlertChat, a AlertSubscription) (AlertSubscription, error) {
	id, err := newID()
	if err != nil {
		return AlertSubscription{}, err
	}
	a.ID, a.Chat = id, c
	err = s.exec(ctx, `INSERT INTO alert_subscriptions(id,owner,backend_id,session_id,matchers,min_severity,delivery,name) VALUES(?,?,?,?,?,?,?,?)`, id, c.Owner, c.Backend, c.Session, a.Matchers, a.MinSeverity, a.Delivery, a.Name)
	return a, err
}

func (s *Store) UnsubscribeAlerts(ctx context.Context, c AlertChat, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, s.q(`DELETE FROM alert_subscriptions WHERE id=? AND owner=? AND backend_id=? AND session_id=?`), id, c.Owner, c.Backend, c.Session)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n != 0, err
}

func (s *Store) AlertSubscriptions(ctx context.Context, c AlertChat) ([]AlertSubscription, error) {
	return s.alertSubscriptions(ctx, ` WHERE owner=? AND backend_id=? AND session_id=?`, c.Owner, c.Backend, c.Session)
}

func (s *Store) AlertTargets(ctx context.Context) ([]AlertSubscription, error) {
	return s.alertSubscriptions(ctx, "")
}

func (s *Store) alertSubscriptions(ctx context.Context, where string, args ...any) ([]AlertSubscription, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT id,owner,backend_id,session_id,matchers,min_severity,delivery,name FROM alert_subscriptions`+where+` ORDER BY id`), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AlertSubscription{}
	for rows.Next() {
		var a AlertSubscription
		if err := rows.Scan(&a.ID, &a.Chat.Owner, &a.Chat.Backend, &a.Chat.Session, &a.Matchers, &a.MinSeverity, &a.Delivery, &a.Name); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) alertTx(ctx context.Context) (*sql.Tx, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	if s.Postgres() {
		if _, err = tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(735216789)`); err != nil {
			_ = tx.Rollback()
			return nil, err
		}
	}
	return tx, nil
}

func (s *Store) EnqueueAlerts(ctx context.Context, events []AlertEvent) (int, error) {
	if len(events) == 0 {
		return 0, nil
	}
	tx, err := s.alertTx(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now()
	count := 0
	batches := map[string]string{}
	for _, event := range events {
		id := batches[event.Subscription]
		if id == "" {
			id, err = s.alertBatchID(ctx, tx, event.Subscription, now)
			if err != nil {
				return 0, err
			}
			batches[event.Subscription] = id
		}
		res, err := tx.ExecContext(ctx, s.q(`INSERT INTO alert_events(subscription,event_key,batch,payload) SELECT id,?,?,? FROM alert_subscriptions WHERE id=? ON CONFLICT DO NOTHING`), event.Key, id, event.Payload, event.Subscription)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		if n == 0 {
			continue
		}
		if _, err = tx.ExecContext(ctx, s.q(`INSERT INTO alert_batches(id,subscription,due) VALUES(?,?,?) ON CONFLICT DO NOTHING`), id, event.Subscription, now.Add(AlertMergeWindow).UnixMilli()); err != nil {
			return 0, err
		}
		count++
	}
	return count, tx.Commit()
}

func (s *Store) alertBatchID(ctx context.Context, tx *sql.Tx, sub string, now time.Time) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, s.q(`SELECT id FROM alert_batches WHERE subscription=? AND due>? AND mode=''`), sub, now.UnixMilli()).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return newID()
	}
	return id, err
}

func (s *Store) ClaimAlerts(ctx context.Context) (AlertBatch, bool, error) {
	tx, err := s.alertTx(ctx)
	if err != nil {
		return AlertBatch{}, false, err
	}
	defer func() { _ = tx.Rollback() }()
	now := s.now()
	var b AlertBatch
	var requested string
	err = tx.QueryRowContext(ctx, s.q(`SELECT b.id,b.mode,s.owner,s.backend_id,s.session_id,s.delivery FROM alert_batches b JOIN alert_subscriptions s ON s.id=b.subscription WHERE b.due<=? AND b.retry<=? ORDER BY b.due,b.id LIMIT 1`), now.UnixMilli(), now.UnixMilli()).Scan(&b.ID, &b.Mode, &b.Chat.Owner, &b.Chat.Backend, &b.Chat.Session, &requested)
	if errors.Is(err, sql.ErrNoRows) {
		return b, false, nil
	}
	if err != nil {
		return b, false, err
	}
	if b.Mode == "" {
		b.Mode, err = s.alertMode(ctx, tx, b.Chat, requested, now)
		if err != nil {
			return b, false, err
		}
	}
	if _, err = tx.ExecContext(ctx, s.q(`UPDATE alert_batches SET mode=?,retry=? WHERE id=?`), b.Mode, now.Add(time.Minute).UnixMilli(), b.ID); err != nil {
		return b, false, err
	}
	rows, err := tx.QueryContext(ctx, s.q(`SELECT payload FROM alert_events WHERE batch=? ORDER BY event_key`), b.ID)
	if err != nil {
		return b, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return b, false, err
		}
		b.Payloads = append(b.Payloads, p)
	}
	if err := rows.Err(); err != nil {
		return b, false, err
	}
	return b, true, tx.Commit()
}

func (s *Store) alertMode(ctx context.Context, tx *sql.Tx, c AlertChat, requested string, now time.Time) (string, error) {
	if requested != AlertWake {
		return AlertQueue, nil
	}
	if _, err := tx.ExecContext(ctx, s.q(`DELETE FROM alert_wakes WHERE at<=?`), now.Add(-AlertWakeWindow).UnixMilli()); err != nil {
		return "", err
	}
	var n int
	if err := tx.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM alert_wakes WHERE owner=? AND backend_id=? AND session_id=?`), c.Owner, c.Backend, c.Session).Scan(&n); err != nil {
		return "", err
	}
	if n >= AlertWakeLimit {
		return AlertQueue, nil
	}
	_, err := tx.ExecContext(ctx, s.q(`INSERT INTO alert_wakes(owner,backend_id,session_id,at) VALUES(?,?,?,?)`), c.Owner, c.Backend, c.Session, now.UnixMilli())
	return AlertWake, err
}

func (s *Store) CompleteAlerts(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, s.q(`UPDATE alert_events SET payload='',batch='' WHERE batch=?`), id); err != nil {
		return err
	}
	if _, err = tx.ExecContext(ctx, s.q(`DELETE FROM alert_batches WHERE id=?`), id); err != nil {
		return err
	}
	return tx.Commit()
}
