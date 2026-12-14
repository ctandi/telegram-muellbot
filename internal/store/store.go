// Package store is the only place in the program that talks to the database.
// All SQL lives here (PLAN.md §5), so a later change of the database technology
// would stay inside this package.
//
// The database is SQLite in WAL mode. Two connection pools share one file:
//   - W: exactly ONE connection, for all writes. SQLite allows one writer at a
//     time anyway; funnelling writes through one connection avoids "database is
//     locked" errors.
//   - R: a few read-only connections, for menus, the scheduler and the status page.
//     In WAL mode readers never block the writer, and the writer never blocks readers.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	_ "modernc.org/sqlite" // registers the pure-Go "sqlite" driver (no CGO needed)
)

// Store gives access to the database.
type Store struct {
	W *sql.DB // single writer connection
	R *sql.DB // read-only pool
}

// Open opens (and, if needed, creates and migrates) the database file at path.
func Open(ctx context.Context, path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create database directory: %w", err)
		}
	}

	// The writer goes first: it creates the file and brings the schema up to date.
	w, err := sql.Open("sqlite", dsn(path, false))
	if err != nil {
		return nil, fmt.Errorf("open writer: %w", err)
	}
	w.SetMaxOpenConns(1)
	if err := w.PingContext(ctx); err != nil {
		w.Close()
		return nil, fmt.Errorf("open database %s: %w", path, err)
	}
	if err := migrate(ctx, w); err != nil {
		w.Close()
		return nil, err
	}

	r, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		w.Close()
		return nil, fmt.Errorf("open reader: %w", err)
	}
	r.SetMaxOpenConns(4)
	if err := r.PingContext(ctx); err != nil {
		w.Close()
		r.Close()
		return nil, fmt.Errorf("open read-only connections: %w", err)
	}

	s := &Store{W: w, R: r}
	// Lets SQLite refresh its query statistics. Cheap, and recommended at startup (PLAN.md §5.4).
	if _, err := w.ExecContext(ctx, "PRAGMA optimize"); err != nil {
		s.Close()
		return nil, fmt.Errorf("pragma optimize: %w", err)
	}
	return s, nil
}

// dsn builds the connection string. Pragmas are set here rather than after
// opening, because the pool opens new connections on demand and every one of
// them must get the same settings.
func dsn(path string, readOnly bool) string {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")  // wait up to 5 s instead of failing when the file is busy
	q.Add("_pragma", "foreign_keys(1)")     // SQLite ignores foreign keys unless asked, per connection
	q.Add("_pragma", "synchronous(NORMAL)") // safe in WAL mode, and much faster than FULL
	q.Add("_pragma", "temp_store(MEMORY)")
	q.Add("_pragma", "cache_size(-20000)") // about 20 MB of page cache
	if readOnly {
		// The journal mode is stored in the database file, so readers don't set it.
		q.Add("_pragma", "query_only(1)")
	} else {
		q.Add("_pragma", "journal_mode(WAL)")
		// Take the write lock when a transaction starts, not at its first write.
		// Otherwise a read that later turns into a write can fail with "database is locked".
		q.Set("_txlock", "immediate")
	}
	return path + "?" + q.Encode()
}

// Close closes both pools. Run it last when shutting down.
func (s *Store) Close() error {
	return errors.Join(s.R.Close(), s.W.Close())
}

// Ping checks that the database answers. Used by the health check.
func (s *Store) Ping(ctx context.Context) error {
	return s.R.PingContext(ctx)
}

// CheckFile is a light check for the "healthcheck" subcommand when the web
// interface is off: can the database file be opened and read?
// It never creates or changes anything.
func CheckFile(ctx context.Context, path string) error {
	if _, err := os.Stat(path); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	return db.PingContext(ctx)
}
