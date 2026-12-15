// Package store keeps log lines in one SQLite file (ADR 0008). It is the only
// importer of the SQLite driver. Send is safe from several goroutines.
package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
)

const schemaVersion = 1

const createSQL = `
CREATE TABLE lines (
	id INTEGER PRIMARY KEY,
	host TEXT NOT NULL,
	container TEXT NOT NULL,
	ts INTEGER NOT NULL,
	stream INTEGER NOT NULL,
	text BLOB NOT NULL,
	container_id TEXT NOT NULL,
	image TEXT NOT NULL,
	compose_project TEXT NOT NULL,
	compose_service TEXT NOT NULL
);
CREATE INDEX lines_container_host_ts ON lines(container, host, ts, id);
PRAGMA user_version = 1;`

const insertSQL = `INSERT INTO lines (host, container, ts, stream, text, container_id, image, compose_project, compose_service)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`

const lastAnyHostSQL = `SELECT host, container, ts, stream, text, container_id, image, compose_project, compose_service
FROM lines WHERE container = ? AND ts >= ? ORDER BY ts DESC, id DESC LIMIT ?`

const lastOneHostSQL = `SELECT host, container, ts, stream, text, container_id, image, compose_project, compose_service
FROM lines WHERE container = ? AND ts >= ? AND host = ? ORDER BY ts DESC, id DESC LIMIT ?`

var (
	minTime = time.Date(1678, 1, 1, 0, 0, 0, 0, time.UTC)
	maxTime = time.Date(2262, 1, 1, 0, 0, 0, 0, time.UTC)
)

// Store is a set of log lines in one SQLite file.
type Store struct {
	db   *sql.DB
	path string
}

// Open opens the store at path, creating the file (mode 0600) and the schema
// if they do not exist.
func Open(path string) (*Store, error) {
	if f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600); err == nil {
		f.Close()
	} else if !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("store %s: %w", path, err)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("store %s: %w", path, err)
	}
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "busy_timeout(5000)")
	u := url.URL{Scheme: "file", Path: abs, RawQuery: q.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("store %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: path}
	if err := s.init(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) init() error {
	ctx := context.Background()
	var v int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	switch {
	case v == schemaVersion:
		return nil
	case v > schemaVersion:
		return fmt.Errorf("store %s has schema version %d; this hub knows %d", s.path, v, schemaVersion)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, createSQL); err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	return nil
}

// Append stores the lines in one transaction. If any line is invalid, none is stored.
func (s *Store) Append(lines ...logline.Line) error {
	for _, l := range lines {
		if l.Time.Before(minTime) || !l.Time.Before(maxTime) {
			return fmt.Errorf("store %s: time %s is outside 1678..2262", s.path, l.Time.UTC().Format(time.RFC3339Nano))
		}
		if l.Stream != logstream.Stdout && l.Stream != logstream.Stderr {
			return fmt.Errorf("store %s: unknown stream %d", s.path, l.Stream)
		}
	}
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, insertSQL)
	if err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	defer stmt.Close()
	for _, l := range lines {
		text := []byte(l.Text)
		if text == nil {
			text = []byte{}
		}
		if _, err := stmt.ExecContext(ctx, l.Host, l.Container, l.Time.UnixNano(), int64(l.Stream), text,
			l.ContainerID, l.Image, l.ComposeProject, l.ComposeService); err != nil {
			return fmt.Errorf("store %s: %w", s.path, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	return nil
}

// Send stores one line. It makes Store a logline.Sink.
func (s *Store) Send(l logline.Line) error { return s.Append(l) }

var _ logline.Sink = (*Store)(nil)

// Last returns the last n lines of container with time >= since, oldest first.
// An empty host matches every host; a zero since means no lower bound.
func (s *Store) Last(ctx context.Context, host, container string, since time.Time, n int) ([]logline.Line, error) {
	if n <= 0 {
		return nil, fmt.Errorf("store %s: n must be at least 1, got %d", s.path, n)
	}
	lo := int64(math.MinInt64)
	if !since.IsZero() {
		lo = since.UnixNano()
	}
	var rows *sql.Rows
	var err error
	if host == "" {
		rows, err = s.db.QueryContext(ctx, lastAnyHostSQL, container, lo, n)
	} else {
		rows, err = s.db.QueryContext(ctx, lastOneHostSQL, container, lo, host, n)
	}
	if err != nil {
		return nil, fmt.Errorf("store %s: %w", s.path, err)
	}
	defer rows.Close()
	var out []logline.Line
	for rows.Next() {
		var l logline.Line
		var ts, stream int64
		var text []byte
		if err := rows.Scan(&l.Host, &l.Container, &ts, &stream, &text, &l.ContainerID, &l.Image, &l.ComposeProject, &l.ComposeService); err != nil {
			return nil, fmt.Errorf("store %s: %w", s.path, err)
		}
		l.Time = time.Unix(0, ts).UTC()
		l.Stream = logstream.Stream(stream)
		l.Text = string(text)
		out = append(out, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store %s: %w", s.path, err)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// Close closes the store.
func (s *Store) Close() error {
	if err := s.db.Close(); err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	return nil
}
