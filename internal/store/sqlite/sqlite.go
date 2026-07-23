// Package sqlite is the SQLite-backed api.Store (0013, §6.1): the engine's one DB
// — registry, source config, artifact index, cursors, ingestion watermark, and
// run history. Pure-Go driver (modernc, no cgo, preserving the static binary);
// embedded goose migrations run on Open.
package sqlite

import (
	"database/sql"
	"embed"
	"fmt"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"

	"github.com/psuijk/silt/internal/api"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Store is the SQLite implementation of api.Store.
type Store struct {
	db *sql.DB
}

// compile-time check that *Store fully satisfies the api.Store contract.
var _ api.Store = (*Store)(nil)

// Open opens (creating if needed) the DB at path, sets WAL + foreign keys, and
// applies any pending migrations. Safe to call repeatedly — migrations are a no-op
// once applied.
//
// The pool is pinned to a single connection (SetMaxOpenConns(1)): concurrent runs
// (0018) write this DB from many goroutines, and SQLite allows only one writer at
// a time — the pool serializes all access in-process so writers queue instead of
// erroring SQLITE_BUSY. This is a SQLite-specific quirk confined to this impl; a
// cloud Postgres Store (§10) uses a normal multi-connection pool.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	for _, pragma := range []string{"PRAGMA journal_mode=WAL", "PRAGMA foreign_keys=ON"} {
		if _, err := db.Exec(pragma); err != nil {
			db.Close()
			return nil, fmt.Errorf("store: %s: %w", pragma, err)
		}
	}
	if err := migrate(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

// Close closes the underlying database.
func (s *Store) Close() error { return s.db.Close() }

// nopLogger silences goose's default stdout chatter; we surface errors via return.
type nopLogger struct{}

func (nopLogger) Fatalf(string, ...any) {}
func (nopLogger) Printf(string, ...any) {}

func migrate(db *sql.DB) error {
	goose.SetBaseFS(migrationsFS)
	goose.SetLogger(nopLogger{})
	if err := goose.SetDialect("sqlite3"); err != nil {
		return fmt.Errorf("store: goose dialect: %w", err)
	}
	if err := goose.Up(db, "migrations"); err != nil {
		return fmt.Errorf("store: migrations: %w", err)
	}
	return nil
}
