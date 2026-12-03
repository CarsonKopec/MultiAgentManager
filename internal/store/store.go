// Package store persists runs and their records in SQLite.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// ErrNotFound is returned when a record does not exist.
var ErrNotFound = errors.New("not found")

// ErrConflict is returned when an optimistic version check fails.
var ErrConflict = errors.New("version conflict")

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Q holds query methods usable inside or outside a transaction.
type Q struct {
	ex  execer
	ctx context.Context
}

// Store is the database handle.
type Store struct {
	Q
	db   *sql.DB
	Path string
}

// Tx is a transaction with the same query methods.
type Tx struct {
	Q
	tx *sql.Tx
}

// Open opens (creating if needed) the database and applies migrations.
func Open(path string) (*Store, error) {
	abs, _ := filepath.Abs(path)
	dsn := "file:" + filepath.ToSlash(abs) +
		"?_pragma=busy_timeout(15000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection serializes writers inside this process; WAL lets other
	// processes (status, export) read concurrently.
	db.SetMaxOpenConns(1)
	s := &Store{Q: Q{ex: db, ctx: context.Background()}, db: db, Path: abs}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate %s: %w", abs, err)
	}
	return s, nil
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		return err
	}
	var cur int
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&cur); err != nil {
		return err
	}
	if cur > len(migrations) {
		return fmt.Errorf("database schema version %d is newer than this build supports (%d); upgrade crew", cur, len(migrations))
	}
	for i := cur; i < len(migrations); i++ {
		tx, err := s.db.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(migrations[i]); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", i+1, err)
		}
		if _, err := tx.Exec(`INSERT INTO schema_migrations(version, applied_at) VALUES (?, ?)`, i+1, ts(time.Now())); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// SchemaVersion returns the applied migration version.
func (s *Store) SchemaVersion() int {
	var v int
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&v)
	return v
}

// Tx runs fn in a transaction, retrying on SQLITE_BUSY.
func (s *Store) Tx(fn func(tx *Tx) error) error {
	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		sqlTx, err := s.db.BeginTx(context.Background(), nil)
		if err != nil {
			if isBusy(err) {
				lastErr = err
				time.Sleep(time.Duration(50*(attempt+1)) * time.Millisecond)
				continue
			}
			return err
		}
		tx := &Tx{Q: Q{ex: sqlTx, ctx: context.Background()}, tx: sqlTx}
		if err := fn(tx); err != nil {
			sqlTx.Rollback()
			return err
		}
		if err := sqlTx.Commit(); err != nil {
			if isBusy(err) {
				lastErr = err
				continue
			}
			return err
		}
		return nil
	}
	return lastErr
}

func isBusy(err error) bool {
	return err != nil && (strings.Contains(err.Error(), "SQLITE_BUSY") || strings.Contains(err.Error(), "database is locked"))
}

// ---- time helpers -------------------------------------------------------

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func tsp(t *time.Time) any {
	if t == nil {
		return nil
	}
	return ts(*t)
}

func parseT(s string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, s)
	return t
}

func parseTP(ns sql.NullString) *time.Time {
	if !ns.Valid || ns.String == "" {
		return nil
	}
	t := parseT(ns.String)
	return &t
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func (q *Q) exec(query string, args ...any) (sql.Result, error) {
	return q.ex.ExecContext(q.ctx, query, args...)
}

func (q *Q) execOne(query string, args ...any) error {
	res, err := q.exec(query, args...)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
