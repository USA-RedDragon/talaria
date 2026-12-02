package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/google/uuid"
)

// MaxPendingSkillShares is how many shared skills may wait for one person.
const MaxPendingSkillShares = 50

// ErrTooManySkillShares is a recipient who already has MaxPendingSkillShares
// shares waiting.
var ErrTooManySkillShares = errors.New("too many skill shares are waiting for this person")

// skillShareLockKey is the first key of the PostgreSQL advisory lock that
// keeps two shares to one person from passing the limit together.
const skillShareLockKey = 0x736b7368 // "sksh"

// SkillShare is a skill one hub user sent another: a zip the recipient
// previews and accepts into their own agent, or declines.
type SkillShare struct {
	ID          string
	From, To    string
	Name        string
	Description string
	Note        string
	Filename    string
	Bundle      []byte
	CreatedAt   time.Time
}

// AddSkillShare stores a pending share and returns its ID.
func (s *Store) AddSkillShare(ctx context.Context, sh SkillShare) (string, error) {
	id := uuid.NewString()
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if s.dialect == postgresDialect {
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2))`, skillShareLockKey, sh.To); err != nil {
				return err
			}
		}
		var n int
		if err := tx.QueryRowContext(ctx, s.q(`SELECT COUNT(*) FROM skill_shares WHERE to_user = ?`), sh.To).Scan(&n); err != nil {
			return err
		}
		if n >= MaxPendingSkillShares {
			return ErrTooManySkillShares
		}
		_, err := tx.ExecContext(ctx, s.q(`INSERT INTO skill_shares (id, from_user, to_user, name, description, note, filename, bundle, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`), id, sh.From, sh.To, sh.Name, sh.Description, sh.Note, sh.Filename, sh.Bundle, s.now().UnixMilli())
		return err
	})
	if err != nil {
		return "", err
	}
	return id, nil
}

const skillShareColumns = `id, from_user, to_user, name, description, note, filename, bundle, created_at`

func scanSkillShare(row interface{ Scan(...any) error }) (SkillShare, error) {
	var (
		sh SkillShare
		at int64
	)
	if err := row.Scan(&sh.ID, &sh.From, &sh.To, &sh.Name, &sh.Description, &sh.Note, &sh.Filename, &sh.Bundle, &at); err != nil {
		return SkillShare{}, err
	}
	sh.CreatedAt = time.UnixMilli(at)
	return sh, nil
}

// SkillShares lists the shares waiting for user, newest first.
func (s *Store) SkillShares(ctx context.Context, user string) ([]SkillShare, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT `+skillShareColumns+` FROM skill_shares WHERE to_user = ? ORDER BY created_at DESC, id`), user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []SkillShare{}
	for rows.Next() {
		sh, err := scanSkillShare(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

// SkillShare returns the share id, only when it is waiting for user.
func (s *Store) SkillShare(ctx context.Context, id, user string) (SkillShare, bool, error) {
	sh, err := scanSkillShare(s.row(ctx, `SELECT `+skillShareColumns+` FROM skill_shares WHERE id = ? AND to_user = ?`, id, user))
	if errors.Is(err, sql.ErrNoRows) {
		return SkillShare{}, false, nil
	}
	if err != nil {
		return SkillShare{}, false, err
	}
	return sh, true, nil
}

// DeleteSkillShare deletes the share id when it is waiting for user; false
// when there is none.
func (s *Store) DeleteSkillShare(ctx context.Context, id, user string) (bool, error) {
	res, err := s.db.ExecContext(ctx, s.q(`DELETE FROM skill_shares WHERE id = ? AND to_user = ?`), id, user)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}
