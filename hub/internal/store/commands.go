package store

import (
	"context"
	"time"

	"github.com/USA-RedDragon/talaria/hub/internal/hub"
)

var _ hub.CommandQueue = (*Store)(nil)

// Commands lists the chat's queued commands, oldest first.
func (s *Store) Commands(ctx context.Context, backendID, sessionID string) ([]hub.QueuedCommand, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT id, text, at FROM command_queue WHERE backend_id = ? AND session_id = ? ORDER BY at, id`), backendID, sessionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []hub.QueuedCommand
	for rows.Next() {
		var c hub.QueuedCommand
		var at int64
		if err := rows.Scan(&c.ID, &c.Text, &at); err != nil {
			return nil, err
		}
		c.At = time.UnixMilli(at)
		out = append(out, c)
	}
	return out, rows.Err()
}

// AddCommand queues c unless a command with its ID waits already.
func (s *Store) AddCommand(ctx context.Context, backendID, sessionID string, c hub.QueuedCommand) (bool, error) {
	res, err := s.db.ExecContext(ctx, s.q(`INSERT INTO command_queue (backend_id, session_id, id, text, at) VALUES (?, ?, ?, ?, ?) ON CONFLICT (backend_id, session_id, id) DO NOTHING`),
		backendID, sessionID, c.ID, c.Text, c.At.UnixMilli())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// TakeCommand deletes the command with this ID, or the oldest when id is "",
// and returns it. Of several replicas that take the same one, one gets it.
func (s *Store) TakeCommand(ctx context.Context, backendID, sessionID, id string) (hub.QueuedCommand, bool, error) {
	for range 5 {
		list, err := s.Commands(ctx, backendID, sessionID)
		if err != nil {
			return hub.QueuedCommand{}, false, err
		}
		var c hub.QueuedCommand
		found := false
		for _, x := range list {
			if id == "" || x.ID == id {
				c, found = x, true
				break
			}
		}
		if !found {
			return hub.QueuedCommand{}, false, nil
		}
		res, err := s.db.ExecContext(ctx, s.q(`DELETE FROM command_queue WHERE backend_id = ? AND session_id = ? AND id = ?`), backendID, sessionID, c.ID)
		if err != nil {
			return hub.QueuedCommand{}, false, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return hub.QueuedCommand{}, false, err
		} else if n > 0 {
			return c, true, nil
		}
		// Another replica took it first: the next oldest, if any, is ours to try.
		if id != "" {
			return hub.QueuedCommand{}, false, nil
		}
	}
	return hub.QueuedCommand{}, false, nil
}

// CommandChats lists the chats that have queued commands.
func (s *Store) CommandChats(ctx context.Context) ([]hub.CommandRef, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT backend_id, session_id FROM command_queue`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []hub.CommandRef
	for rows.Next() {
		var r hub.CommandRef
		if err := rows.Scan(&r.BackendID, &r.SessionID); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
