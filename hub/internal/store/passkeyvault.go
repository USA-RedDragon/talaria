package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ErrVaultConflict is returned by PutPasskeyVault when the hub has a newer
// version than the writer expected: the writer must pull, merge and retry.
var ErrVaultConflict = errors.New("the passkey vault changed; pull and merge again")

// maxVaultSize is the largest vault the hub keeps, in bytes: the encrypted
// envelope of every passkey of a user, never more than a few kilobytes each.
const maxVaultSize = 256 * 1024

// ValidPasskeyVault reports whether vault is a size the hub stores.
func ValidPasskeyVault(vault string) bool {
	return len(vault) <= maxVaultSize
}

// PasskeyVault returns the user's end-to-end-encrypted passkey vault and its
// version: 0 and "" when the hub has none. The vault is opaque to the hub;
// only the user's extensions can decrypt it.
func (s *Store) PasskeyVault(ctx context.Context, user string) (int64, string, error) {
	var version int64
	var vault string
	err := s.row(ctx, s.q(`SELECT version, vault FROM passkey_vaults WHERE "user" = ?`), user).Scan(&version, &vault)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", nil
	}
	if err != nil {
		return 0, "", err
	}
	return version, vault, nil
}

// PutPasskeyVault stores the user's vault when the hub still has ifVersion,
// in one transaction that holds the row (FOR UPDATE on PostgreSQL), so two
// devices can never overwrite each other. The new version is the old one
// plus one.
func (s *Store) PutPasskeyVault(ctx context.Context, user string, ifVersion int64, vault string) error {
	if !ValidPasskeyVault(vault) {
		return errors.New("the passkey vault is too large")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	lock := ""
	if s.dialect == postgresDialect {
		lock = " FOR UPDATE"
	}
	var cur int64
	err = tx.QueryRowContext(ctx, s.q(`SELECT version FROM passkey_vaults WHERE "user" = ?`+lock), user).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		cur = 0
	} else if err != nil {
		return err
	}
	if cur != ifVersion {
		return ErrVaultConflict
	}
	if cur == 0 {
		if _, err := tx.ExecContext(ctx, s.q(`INSERT INTO passkey_vaults ("user", version, vault, updated_at) VALUES (?, 1, ?, ?)`),
			user, vault, s.now().Unix()); err != nil {
			return err
		}
		return tx.Commit()
	}
	res, err := tx.ExecContext(ctx, s.q(`UPDATE passkey_vaults SET version = version + 1, vault = ?, updated_at = ?
		WHERE "user" = ? AND version = ?`), vault, s.now().Unix(), user, ifVersion)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrVaultConflict
	}
	return tx.Commit()
}

// PasskeyComputer is one computer that has the user's passkey vault: its
// hub device id and display name, and when it last pulled or pushed.
type PasskeyComputer struct {
	ID       string
	Name     string
	SyncedAt time.Time
}

// RecordPasskeyVaultSync notes that the device just pulled or pushed the
// user's vault. It keeps one row per device and stores no vault content.
func (s *Store) RecordPasskeyVaultSync(ctx context.Context, user, deviceID string) error {
	at := s.now().Unix()
	return s.exec(ctx, `INSERT INTO passkey_vault_syncs ("user", device_id, synced_at) VALUES (?, ?, ?)
		ON CONFLICT ("user", device_id) DO UPDATE SET synced_at = excluded.synced_at`, user, deviceID, at)
}

// PasskeyVaultComputers lists the user's computers that have the vault,
// newest sync first. A device the user removed from the hub is not listed,
// and a renamed one shows its current name.
func (s *Store) PasskeyVaultComputers(ctx context.Context, user string) ([]PasskeyComputer, error) {
	rows, err := s.db.QueryContext(ctx, s.q(`SELECT d.id, d.name, v.synced_at
		FROM passkey_vault_syncs v JOIN devices d ON d.id = v.device_id
		WHERE v."user" = ? AND d."user" = v."user" AND d.revoked_at = 0
		ORDER BY v.synced_at DESC, d.id`), user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PasskeyComputer{}
	for rows.Next() {
		var c PasskeyComputer
		var at int64
		if err := rows.Scan(&c.ID, &c.Name, &at); err != nil {
			return nil, err
		}
		c.SyncedAt = time.Unix(at, 0)
		out = append(out, c)
	}
	return out, rows.Err()
}
