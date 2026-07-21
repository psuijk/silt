// Package sqlite is the SQLite-backed api.Store (0013, §6.1): the engine's one DB
// — registry, source config, artifact index, cursors, ingestion watermark, run
// history, and job queue. Pure-Go driver (modernc, no cgo, preserving the static
// binary); embedded goose migrations run on Open.
package sqlite

import (
	"database/sql"
	"embed"
	"fmt"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// Store is the SQLite implementation of api.Store.
type Store struct {
	db *sql.DB
}

// Open opens (creating if needed) the DB at path, sets WAL + foreign keys, and
// applies any pending migrations. Safe to call repeatedly — migrations are a no-op
// once applied.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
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
