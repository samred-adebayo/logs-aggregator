// Package store keeps log lines, join tokens and enrolled agents in one SQLite
// file (ADR 0008, ADR 0036). It is the only importer of the SQLite driver. Send
// is safe from several goroutines. Latest says where an agent can resume
// reading a container (ADR 0046). After reads what was stored after a given
// line, for the live tail (ADR 0032). Used and DeleteOldest keep the file under a
// size by deleting the lines stored first (ADR 0043).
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
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
)

const schemaVersion = 2

const createSQL = `
CREATE TABLE IF NOT EXISTS lines (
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
CREATE INDEX IF NOT EXISTS lines_container_host_ts ON lines(container, host, ts, id);`

// agentsSQL is what version 2 adds. It is idempotent, because a hub and
// `hub token` may upgrade the same file at the same moment. Times are Unix
// nanoseconds; used_at and revoked_at are NULL until it happens.
const agentsSQL = `
CREATE TABLE IF NOT EXISTS join_tokens (
	hash BLOB PRIMARY KEY,
	created_at INTEGER NOT NULL,
	expires_at INTEGER NOT NULL,
	used_at INTEGER
);
CREATE TABLE IF NOT EXISTS agents (
	id INTEGER PRIMARY KEY,
	key_hash BLOB NOT NULL UNIQUE,
	host TEXT NOT NULL,
	enrolled_at INTEGER NOT NULL,
	revoked_at INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS agents_active_host ON agents(host) WHERE revoked_at IS NULL;`

// insertSQL stores a line unless it is a repeat (ADR 0035): occurrence (?10)
// is 0, or fewer identical lines than that are stored. The count uses the
// index on (container, host, ts). The id is ?11 or higher: left to itself,
// SQLite gives a new line the id of the newest one if that was deleted.
const insertSQL = `INSERT INTO lines (id, host, container, ts, stream, text, container_id, image, compose_project, compose_service)
SELECT MAX(?11, (SELECT IFNULL(MAX(id), 0) + 1 FROM lines)), ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9
WHERE ?10 = 0 OR (SELECT COUNT(*) FROM lines
	WHERE container = ?2 AND host = ?1 AND ts = ?3 AND container_id = ?6 AND stream = ?4 AND text = ?5) < ?10`

const lastAnyHostSQL = `SELECT id, host, container, ts, stream, text, container_id, image, compose_project, compose_service
FROM lines WHERE container = ? AND ts >= ? ORDER BY ts DESC, id DESC LIMIT ?`

const lastOneHostSQL = `SELECT id, host, container, ts, stream, text, container_id, image, compose_project, compose_service
FROM lines WHERE container = ? AND ts >= ? AND host = ? ORDER BY ts DESC, id DESC LIMIT ?`

// latestSQL finds the newest line of one container on one host with one seek
// on the index on (container, host, ts, id).
const latestSQL = `SELECT ts, container_id FROM lines WHERE container = ? AND host = ? ORDER BY ts DESC, id DESC LIMIT 1`

var (
	minTime = time.Date(1678, 1, 1, 0, 0, 0, 0, time.UTC)
	maxTime = time.Date(2262, 1, 1, 0, 0, 0, 0, time.UTC)
)

// Store is a set of log lines, join tokens and agents in one SQLite file.
type Store struct {
	db   *sql.DB
	path string

	// adding is held while lines are stored, while a step fills a record and
	// while a batch of lines is deleted. It guards last, the highest id that any
	// line has had since the store was opened, deleted ones included, and
	// records, the error counts of the pairs (ADR 0082).
	adding  sync.Mutex
	last    int64
	records map[Container]*record

	now func() time.Time // the clock the records go by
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
	// The busy timeout comes first, so switching to WAL waits for another
	// handle that is opening the same file instead of failing at once.
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(NORMAL)")
	u := url.URL{Scheme: "file", Path: abs, RawQuery: q.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, fmt.Errorf("store %s: %w", path, err)
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, path: path, records: map[Container]*record{}, now: time.Now}
	// Two handles opening one file at once (a hub and `hub token`) can find it
	// locked while one of them switches it to WAL, and SQLite's busy timeout
	// does not cover that step; try again for a few seconds.
	err = s.init()
	for i := 0; i < 200 && err != nil && strings.Contains(err.Error(), "database is locked"); i++ {
		time.Sleep(25 * time.Millisecond)
		err = s.init()
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	if err := db.QueryRow("SELECT IFNULL(MAX(id), 0) FROM lines").Scan(&s.last); err != nil {
		db.Close()
		return nil, fmt.Errorf("store %s: %w", path, err)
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
	// The first statement is a write, so the transaction waits for the write
	// lock instead of failing on a snapshot another upgrade made stale.
	if v < 1 {
		if _, err := tx.ExecContext(ctx, createSQL); err != nil {
			return fmt.Errorf("store %s: %w", s.path, err)
		}
	}
	if _, err := tx.ExecContext(ctx, agentsSQL+fmt.Sprintf("\nPRAGMA user_version = %d;", schemaVersion)); err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	return nil
}

// Append stores the lines in one transaction. If any line is invalid, none is
// stored, and the error wraps logline.ErrRefused. A line with an Occurrence
// above 0 is skipped when the store already holds that many lines with the
// same host, container, container ID, time, stream and text (ADR 0035).
func (s *Store) Append(lines ...logline.Line) error {
	_, err := s.add(lines)
	return err
}

// Add stores one line and returns its id, or 0 if it is a repeat and was not
// stored (see Append). Ids go up in the order in which lines are stored. While
// the store is open no id is given twice, also not that of a deleted line; a
// store that is opened again may do so.
func (s *Store) Add(l logline.Line) (int64, error) {
	ids, err := s.add([]logline.Line{l})
	if err != nil {
		return 0, err
	}
	return ids[0], nil
}

// LastID returns the highest id given so far, or 0 for a store that is empty.
func (s *Store) LastID() int64 {
	s.adding.Lock()
	defer s.adding.Unlock()
	return s.last
}

func (s *Store) add(lines []logline.Line) ([]int64, error) {
	for _, l := range lines {
		if l.Time.Before(minTime) || !l.Time.Before(maxTime) {
			return nil, fmt.Errorf("store %s: time %s is outside 1678..2262: %w", s.path, l.Time.UTC().Format(time.RFC3339Nano), logline.ErrRefused)
		}
		if l.Stream != logstream.Stdout && l.Stream != logstream.Stderr {
			return nil, fmt.Errorf("store %s: unknown stream %d: %w", s.path, l.Stream, logline.ErrRefused)
		}
	}
	s.adding.Lock()
	defer s.adding.Unlock()
	last, ids := s.last, make([]int64, len(lines))
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("store %s: %w", s.path, err)
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx, insertSQL)
	if err != nil {
		return nil, fmt.Errorf("store %s: %w", s.path, err)
	}
	defer stmt.Close()
	for i, l := range lines {
		text := []byte(l.Text)
		if text == nil {
			text = []byte{}
		}
		res, err := stmt.ExecContext(ctx, l.Host, l.Container, l.Time.UnixNano(), int64(l.Stream), text,
			l.ContainerID, l.Image, l.ComposeProject, l.ComposeService, int64(l.Occurrence), last+1)
		if err != nil {
			return nil, fmt.Errorf("store %s: %w", s.path, err)
		}
		if n, err := res.RowsAffected(); err != nil {
			return nil, fmt.Errorf("store %s: %w", s.path, err)
		} else if n == 0 {
			continue
		}
		if last, err = res.LastInsertId(); err != nil {
			return nil, fmt.Errorf("store %s: %w", s.path, err)
		}
		ids[i] = last
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("store %s: %w", s.path, err)
	}
	s.last = last
	s.note(lines, ids)
	return ids, nil
}

// Send stores one line, unless it is a repeat (see Append). It makes Store a logline.Sink.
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
		if err := rows.Scan(&l.ID, &l.Host, &l.Container, &ts, &stream, &text, &l.ContainerID, &l.Image, &l.ComposeProject, &l.ComposeService); err != nil {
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

// Latest returns the time of the newest line of container on host, but only
// when that line has containerID (ADR 0046). With no lines, a newest line of
// another ID, or an empty containerID, it returns false. It is one seek on
// the index, so it reads few pages however large the store is.
func (s *Store) Latest(ctx context.Context, host, container, containerID string) (time.Time, bool, error) {
	if containerID == "" {
		return time.Time{}, false, nil
	}
	var ts int64
	var id string
	err := s.db.QueryRowContext(ctx, latestSQL, container, host).Scan(&ts, &id)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("store %s: %w", s.path, err)
	}
	if id != containerID {
		return time.Time{}, false, nil
	}
	return time.Unix(0, ts).UTC(), true, nil
}

// Close closes the store.
func (s *Store) Close() error {
	if err := s.db.Close(); err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	return nil
}

// The pair statements each seek the index on one or two leading columns and
// stop at the first entry, so none walks the lines of the pair it leaves:
// containerFirstSQL finds the first pair of the first container at or after a
// name; containerNextSQL the first pair of the next container after a name;
// hostFirstSQL the first host of a container at or after a host; hostNextSQL
// the first host of that container after a host.
const containerFirstSQL = `SELECT container, host FROM lines WHERE container >= ? ORDER BY container, host LIMIT 1`

const containerNextSQL = `SELECT container, host FROM lines WHERE container > ? ORDER BY container, host LIMIT 1`

const hostFirstSQL = `SELECT container, host FROM lines WHERE container = ? AND host >= ? ORDER BY host LIMIT 1`

const hostNextSQL = `SELECT container, host FROM lines WHERE container = ? AND host > ? ORDER BY host LIMIT 1`

// betweenTieSQL reads the rest of one timestamp, after a row id, for one host
// of one container. betweenRangeSQL reads the lines from a time on, before an
// end time. Each seeks on the index; one statement on (ts, id) > (?, ?) would
// walk every line that shares the cursor's timestamp.
const betweenCols = `SELECT id, host, container, ts, stream, text, container_id, image, compose_project, compose_service
FROM lines WHERE container = ? AND host = ? AND `

const betweenTieSQL = betweenCols + `ts = ? AND id > ? AND ts < ? ORDER BY id LIMIT ?`

const betweenRangeSQL = betweenCols + `ts >= ? AND ts < ? ORDER BY ts, id LIMIT ?`

// newestTieSQL reads the lines of one timestamp before a row id, newest first,
// for one host of one container; newestRangeSQL reads the lines from a time on
// and before an end time, newest first. They walk the index backwards, and
// mirror betweenTieSQL and betweenRangeSQL.
const newestTieSQL = betweenCols + `ts = ? AND id < ? AND ts >= ? ORDER BY id DESC LIMIT ?`

const newestRangeSQL = betweenCols + `ts >= ? AND ts < ? ORDER BY ts DESC, id DESC LIMIT ?`

// Container names one container on one host.
type Container struct{ Host, Name string }

// Cursor is a position in the order of lines: the time in Unix nanoseconds and
// the row id of a line. Between and BetweenNewest give that of the last line
// returned. Search and Errors, whose lines can be of several containers,
// may also give that of the last line they read. The zero value means "from the
// start" for Between and for Errors oldest first, and "from the end" for
// BetweenNewest, Search and Errors newest first. The fields are exported so a
// later web page can put them in a link.
type Cursor struct{ TS, ID int64 }

// pair runs one of the pair statements and reports whether a row was found.
func (s *Store) pair(ctx context.Context, q string, args ...any) (Container, bool, error) {
	var c Container
	err := s.db.QueryRowContext(ctx, q, args...).Scan(&c.Name, &c.Host)
	if errors.Is(err, sql.ErrNoRows) {
		return c, false, nil
	}
	if err != nil {
		return c, false, fmt.Errorf("store %s: %w", s.path, err)
	}
	return c, true, nil
}

// Containers lists each (host, container) pair that has lines, ordered by
// container name then host. An empty host means every host. It jumps from one
// pair to the next with index seeks, so its cost grows with the number of
// pairs, not lines.
func (s *Store) Containers(ctx context.Context, host string) ([]Container, error) {
	var out []Container
	c, ok, err := s.pair(ctx, containerFirstSQL, "")
	for {
		if err != nil {
			return nil, err
		}
		if !ok {
			return out, nil
		}
		if host == "" || c.Host == host {
			out = append(out, c)
		}
		name := c.Name
		if c, ok, err = s.pair(ctx, hostNextSQL, name, c.Host); err == nil && !ok {
			c, ok, err = s.pair(ctx, containerNextSQL, name)
		}
	}
}

// nanos converts t to Unix nanoseconds, clamping times outside minTime..maxTime
// instead of overflowing. A zero t gives zeroVal.
func nanos(t time.Time, zeroVal int64) int64 {
	switch {
	case t.IsZero():
		return zeroVal
	case t.Before(minTime):
		return math.MinInt64
	case !t.Before(maxTime):
		return math.MaxInt64
	}
	return t.UnixNano()
}

type rowLine struct {
	id int64
	ts int64
	l  logline.Line
}

// afterSQL reads lines in the order they were stored, between two ids. NOT
// INDEXED keeps the planner on the table, whose order that is, so the cost is
// bounded by the distance between the ids (see TestAfterPlan).
const afterSQL = `SELECT id, host, container, ts, stream, text, container_id, image, compose_project, compose_service
FROM lines NOT INDEXED WHERE id > ?1 AND id <= ?2 AND container = ?3 AND (?4 = '' OR host = ?4) ORDER BY id LIMIT ?5`

// After returns lines of container whose ids are above after and at most upTo,
// in the order they were stored. It stops after n lines, or after the line with
// which their text reaches size bytes, so it returns at least one if there is
// one. It also returns the id up to which the caller now has every line: upTo,
// or that of the last line when it stopped early. An empty host means every
// host. It reads past the lines of other containers in between, so keep the two
// ids close.
func (s *Store) After(ctx context.Context, host, container string, after, upTo int64, n, size int) ([]logline.Line, int64, error) {
	rows, err := s.readLines(ctx, size, afterSQL, after, upTo, container, host, n)
	if err != nil {
		return nil, after, err
	}
	reached := upTo
	if len(rows) > 0 && (len(rows) >= n || textBytes(rows) >= size) {
		reached = rows[len(rows)-1].id
	}
	out := make([]logline.Line, len(rows))
	for i, r := range rows {
		out[i] = r.l
	}
	return out, reached, nil
}

// PageBytes ends a page of Between, BetweenNewest, Search or Errors early: the
// line with which the text of the page reaches this size is its last. A line can
// be almost 4 MiB long, so a number of lines alone does not limit the memory a
// page takes.
const PageBytes = 4 << 20

// Full reports whether lines, a page that Between or BetweenNewest gave for n
// lines, ended because it was full. If it did not, there are no more for now.
func Full(lines []logline.Line, n int) bool {
	size := 0
	for _, l := range lines {
		size += len(l.Text)
	}
	return len(lines) >= n || size >= PageBytes
}

func textBytes(rows []rowLine) int {
	size := 0
	for _, r := range rows {
		size += len(r.l.Text)
	}
	return size
}

// firstPage cuts the merged lines of several hosts to one page. A host whose own
// read ended early has filled a page by itself, so the cut comes at or before its
// last line, and none of the lines it did not read is jumped over.
func firstPage(all []rowLine, n int) []rowLine {
	size := 0
	for i, r := range all {
		if size += len(r.l.Text); i+1 == n || size >= PageBytes {
			return all[:i+1]
		}
	}
	return all
}

// betweenHost reads one page of one host after lo: first the rest of lo's
// timestamp, then later times. Each result is closed before the next query,
// because the store has one connection.
func (s *Store) betweenHost(ctx context.Context, host, container string, lo Cursor, hi int64, n int) ([]rowLine, error) {
	var out []rowLine
	from := lo.TS
	if lo.ID != 0 {
		var err error
		if out, err = s.readLines(ctx, PageBytes, betweenTieSQL, container, host, lo.TS, lo.ID, hi, n); err != nil {
			return nil, err
		}
		if lo.TS == math.MaxInt64 {
			return out, nil
		}
		from = lo.TS + 1
	}
	size := textBytes(out)
	if len(out) >= n || size >= PageBytes {
		return out, nil
	}
	rest, err := s.readLines(ctx, PageBytes-size, betweenRangeSQL, container, host, from, hi, n-len(out))
	if err != nil {
		return nil, err
	}
	return append(out, rest...), nil
}

// newestHost reads one page of one host before hi, newest first: first
// the lines of hi's timestamp with a lower id, then earlier times, none before
// lo. A hi with ID 0 means every line before its timestamp.
func (s *Store) newestHost(ctx context.Context, host, container string, lo int64, hi Cursor, n int) ([]rowLine, error) {
	var out []rowLine
	if hi.ID != 0 {
		var err error
		if out, err = s.readLines(ctx, PageBytes, newestTieSQL, container, host, hi.TS, hi.ID, lo, n); err != nil {
			return nil, err
		}
		if hi.TS == math.MinInt64 {
			return out, nil
		}
	}
	size := textBytes(out)
	if len(out) >= n || size >= PageBytes {
		return out, nil
	}
	rest, err := s.readLines(ctx, PageBytes-size, newestRangeSQL, container, host, lo, hi.TS, n-len(out))
	if err != nil {
		return nil, err
	}
	return append(out, rest...), nil
}

// readLines reads what q finds, up to the line with which the text reaches size
// bytes. It leaves the rest in the file: SQLite reads row by row.
func (s *Store) readLines(ctx context.Context, size int, q string, args ...any) ([]rowLine, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("store %s: %w", s.path, err)
	}
	defer rows.Close()
	var out []rowLine
	for size > 0 && rows.Next() {
		var r rowLine
		var stream int64
		var text []byte
		l := &r.l
		if err := rows.Scan(&r.id, &l.Host, &l.Container, &r.ts, &stream, &text, &l.ContainerID, &l.Image, &l.ComposeProject, &l.ComposeService); err != nil {
			return nil, fmt.Errorf("store %s: %w", s.path, err)
		}
		l.ID = r.id
		l.Time = time.Unix(0, r.ts).UTC()
		l.Stream = logstream.Stream(stream)
		l.Text = string(text)
		out = append(out, r)
		size -= len(text)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store %s: %w", s.path, err)
	}
	return out, nil
}

// Between returns up to n lines of container with start <= time < end, oldest
// first, ordered by time and then by stored order, and fewer when they are
// long (see PageBytes). An empty host means every host; a zero start or end
// means no bound. Pass the zero Cursor for the first page, then the Cursor each
// call returns for the next. The returned cursor is the position of the last
// line returned, or after unchanged when there is none. Full says whether there
// may be more; a line stored later with a time before the cursor is not
// returned by that paging run. A cursor before start is ignored.
func (s *Store) Between(ctx context.Context, host, container string, start, end time.Time, after Cursor, n int) ([]logline.Line, Cursor, error) {
	if n <= 0 {
		return nil, after, fmt.Errorf("store %s: n must be at least 1, got %d", s.path, n)
	}
	lo := Cursor{TS: nanos(start, math.MinInt64)}
	if after.ID != 0 && after.TS >= lo.TS {
		lo = after
	}
	hi := nanos(end, math.MaxInt64)
	var all []rowLine
	if host != "" {
		var err error
		if all, err = s.betweenHost(ctx, host, container, lo, hi, n); err != nil {
			return nil, after, err
		}
	} else {
		var hosts []string
		c, ok, err := s.pair(ctx, hostFirstSQL, container, "")
		for {
			if err != nil {
				return nil, after, err
			}
			if !ok {
				break
			}
			hosts = append(hosts, c.Host)
			c, ok, err = s.pair(ctx, hostNextSQL, container, c.Host)
		}
		for _, h := range hosts {
			rs, err := s.betweenHost(ctx, h, container, lo, hi, n)
			if err != nil {
				return nil, after, err
			}
			all = append(all, rs...)
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].ts != all[j].ts {
				return all[i].ts < all[j].ts
			}
			return all[i].id < all[j].id
		})
		all = firstPage(all, n)
	}
	if len(all) == 0 {
		return nil, after, nil
	}
	out := make([]logline.Line, len(all))
	for i, r := range all {
		out[i] = r.l
	}
	last := all[len(all)-1]
	return out, Cursor{TS: last.ts, ID: last.id}, nil
}

// BetweenNewest is Between the other way round: up to n lines of container
// with start <= time < end, newest first, ordered by time and then by stored
// order, both descending, and fewer when they are long (see PageBytes). An
// empty host means every host; a zero start or end means no bound. Pass the
// zero Cursor for the first page, then the Cursor each call returns for the
// next: the position of the last (oldest) line returned, or before unchanged
// when there is none. Full says whether there may be more; a line stored later
// that sorts after the cursor, including one with the cursor's exact time, is
// not returned by that paging run. A cursor at or after end is ignored; one
// before start gives no lines.
func (s *Store) BetweenNewest(ctx context.Context, host, container string, start, end time.Time, before Cursor, n int) ([]logline.Line, Cursor, error) {
	if n <= 0 {
		return nil, before, fmt.Errorf("store %s: n must be at least 1, got %d", s.path, n)
	}
	lo := nanos(start, math.MinInt64)
	hi := Cursor{TS: nanos(end, math.MaxInt64)}
	if before.ID != 0 && before.TS < hi.TS {
		hi = before
	}
	var all []rowLine
	if host != "" {
		var err error
		if all, err = s.newestHost(ctx, host, container, lo, hi, n); err != nil {
			return nil, before, err
		}
	} else {
		var hosts []string
		c, ok, err := s.pair(ctx, hostFirstSQL, container, "")
		for {
			if err != nil {
				return nil, before, err
			}
			if !ok {
				break
			}
			hosts = append(hosts, c.Host)
			c, ok, err = s.pair(ctx, hostNextSQL, container, c.Host)
		}
		for _, h := range hosts {
			rs, err := s.newestHost(ctx, h, container, lo, hi, n)
			if err != nil {
				return nil, before, err
			}
			all = append(all, rs...)
		}
		sort.Slice(all, func(i, j int) bool {
			if all[i].ts != all[j].ts {
				return all[i].ts > all[j].ts
			}
			return all[i].id > all[j].id
		})
		all = firstPage(all, n)
	}
	if len(all) == 0 {
		return nil, before, nil
	}
	out := make([]logline.Line, len(all))
	for i, r := range all {
		out[i] = r.l
	}
	last := all[len(all)-1]
	return out, Cursor{TS: last.ts, ID: last.id}, nil
}

// deleteBatch is the most lines one DELETE statement removes.
const deleteBatch = 1000

// deleteSQL removes the oldest lines of one pair before a time. The inner
// SELECT seeks on the index in its order; the outer statement then looks up
// each row by its id. Both must stay index searches (see TestQueryPlans).
const deleteSQL = `DELETE FROM lines WHERE id IN (
SELECT id FROM lines WHERE container = ? AND host = ? AND ts < ? ORDER BY ts, id LIMIT ?)`

// DeleteBefore deletes the lines whose time is before cutoff and returns how
// many it deleted, counting the ones already gone if it returns an error. It
// finds each (container, host) pair with Containers, then deletes that
// pair's old lines at most deleteBatch at a time. Each statement runs on its
// own and holds nothing afterwards, so Send and Append can run between
// batches. A line exactly at cutoff stays. The file does not shrink: SQLite
// reuses the freed pages.
func (s *Store) DeleteBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	if cutoff.Before(minTime) || !cutoff.Before(maxTime) {
		return 0, fmt.Errorf("store %s: cutoff %s is outside 1678..2262", s.path, cutoff.UTC().Format(time.RFC3339Nano))
	}
	ts := cutoff.UnixNano()
	pairs, err := s.Containers(ctx, "")
	if err != nil {
		return 0, err
	}
	var total int64
	for _, p := range pairs {
		for {
			n, err := s.deletePair(ctx, p, ts)
			if err != nil {
				return total, err
			}
			total += n
			if n < deleteBatch {
				break
			}
		}
	}
	return total, nil
}

// deletePair deletes one batch of the lines of p before ts. The record of p
// gives up the hours up to that of ts first, so its count is right also when
// the delete fails.
func (s *Store) deletePair(ctx context.Context, p Container, ts int64) (int64, error) {
	s.adding.Lock()
	defer s.adding.Unlock()
	s.lose(p, hourOf(ts), s.now())
	res, err := s.db.ExecContext(ctx, deleteSQL, p.Name, p.Host, ts, deleteBatch)
	if err != nil {
		return 0, fmt.Errorf("store %s: %w", s.path, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store %s: %w", s.path, err)
	}
	return n, nil
}

// trimSQL removes the lines stored first, whatever their container or time.
// NOT INDEXED keeps the planner off the covering index, so the inner SELECT
// reads the table in rowid order and stops at the limit (see TestTrimPlan).
const trimSQL = `DELETE FROM lines WHERE id IN (
SELECT id FROM lines NOT INDEXED ORDER BY id LIMIT ?)`

// trimNewestSQL gives the newest time of each pair among the lines that trimSQL
// would remove. It reads the same rows the same way, and not their text.
const trimNewestSQL = `SELECT container, host, MAX(ts) FROM (
SELECT container, host, ts FROM lines NOT INDEXED ORDER BY id LIMIT ?) GROUP BY container, host`

// trim deletes one batch of the lines stored first. The records give up the
// hours of those lines first.
func (s *Store) trim(ctx context.Context) (int64, error) {
	s.adding.Lock()
	defer s.adding.Unlock()
	if len(s.records) > 0 {
		if err := s.loseOldest(ctx); err != nil {
			return 0, err
		}
	}
	res, err := s.db.ExecContext(ctx, trimSQL, deleteBatch)
	if err != nil {
		return 0, fmt.Errorf("store %s: %w", s.path, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("store %s: %w", s.path, err)
	}
	return n, nil
}

// loseOldest is called with adding held.
func (s *Store) loseOldest(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, trimNewestSQL, deleteBatch)
	if err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	defer rows.Close()
	now := s.now()
	for rows.Next() {
		var c Container
		var ts int64
		if err := rows.Scan(&c.Name, &c.Host, &ts); err != nil {
			return fmt.Errorf("store %s: %w", s.path, err)
		}
		s.lose(c, hourOf(ts), now)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("store %s: %w", s.path, err)
	}
	return nil
}

// Used returns the bytes of the store file that hold data: SQLite's pages
// minus its free pages, times the page size (ADR 0043). The -wal file is not
// counted, and the file itself never shrinks below what it once reached.
func (s *Store) Used(ctx context.Context) (int64, error) {
	var n int64
	err := s.db.QueryRowContext(ctx,
		`SELECT ((SELECT page_count FROM pragma_page_count) - (SELECT freelist_count FROM pragma_freelist_count)) * (SELECT page_size FROM pragma_page_size)`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("store %s: %w", s.path, err)
	}
	return n, nil
}

// DeleteOldest deletes the lines stored first, deleteBatch at a time, until
// Used is at most max or no line is left, and returns how many it deleted,
// counting the ones already gone if it returns an error. max below 1 is an
// error. Each statement runs on its own, so Send and Append run between
// batches (ADR 0043).
func (s *Store) DeleteOldest(ctx context.Context, max int64) (int64, error) {
	if max < 1 {
		return 0, fmt.Errorf("store %s: size limit %d is below 1", s.path, max)
	}
	var total int64
	for {
		used, err := s.Used(ctx)
		if err != nil {
			return total, err
		}
		if used <= max {
			return total, nil
		}
		n, err := s.trim(ctx)
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, nil
		}
		total += n
	}
}
