package store_test

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/USA-RedDragon/talaria/hub/internal/store"
)

func TestMigrationCompatibility(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "compat.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	reopen := func() error {
		s, e := store.Open(ctx, path)
		if e != nil {
			return e
		}
		return s.Close()
	}
	if err := reopen(); err != nil {
		t.Fatal(err)
	}
	var version int
	if err := db.QueryRowContext(ctx, `SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil || version > 31 && store.SchemaVersion() == 32 {
		t.Fatalf("rollback guard sees %d: %v", version, err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO schema_additions(version,applied_at) VALUES (?,0)`, store.SchemaVersion()+1); err != nil {
		t.Fatal(err)
	}
	if err := reopen(); err != nil {
		t.Fatalf("future additive change: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO schema_migrations(version,applied_at) VALUES (?,0)`, store.SchemaVersion()+2); err != nil {
		t.Fatal(err)
	}
	if err := reopen(); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatalf("future breaking change: %v", err)
	}
}
