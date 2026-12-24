package store

// A search has no text index to go by (ADR 0077): it reads the lines newest
// first and compares each one. The errors-only list (ADR 0082) reads the same
// way, newest or oldest first, and judges each line with logline.IsError. The
// store has one connection, so both read in short steps and hold nothing
// between them.

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
)

const (
	// searchTime is how long a page of a search reads before it ends.
	searchTime = 2 * time.Second
	// A step reads at most searchStepLines lines of one pair, and ends with the
	// line with which their text reaches searchStepBytes.
	searchStepLines = 1000
	searchStepBytes = 256 << 10
)

// searchTieSQL and searchRangeSQL have the conditions and order of
// newestTieSQL and newestRangeSQL, and read only what is needed to compare a
// line and to say where it is. searchLineSQL reads the rest of a line found.
const searchCols = `SELECT id, ts, text FROM lines WHERE container = ? AND host = ? AND `

const searchTieSQL = searchCols + `ts = ? AND id < ? AND ts >= ? ORDER BY id DESC LIMIT ?`

const searchRangeSQL = searchCols + `ts >= ? AND ts < ? ORDER BY ts DESC, id DESC LIMIT ?`

// searchOldestTieSQL and searchOldestRangeSQL are the same the other way
// round: they mirror betweenTieSQL and betweenRangeSQL.
const searchOldestTieSQL = searchCols + `ts = ? AND id > ? AND ts < ? ORDER BY id LIMIT ?`

const searchOldestRangeSQL = searchCols + `ts >= ? AND ts < ? ORDER BY ts, id LIMIT ?`

const searchLineSQL = `SELECT host, container, stream, container_id, image, compose_project, compose_service
FROM lines WHERE id = ?`

// newer reports whether a is nearer the newest end of the order of lines than
// b. A position with ID 0 stands before every line of its time.
func newer(a, b Cursor) bool {
	return a.TS > b.TS || a.TS == b.TS && a.ID > b.ID
}

// searchPair is how far a reading has got with the lines of one pair: it has
// read every line, within its bounds, that does not come after at in the
// direction it reads.
type searchPair struct {
	Container
	at      Cursor
	stepped bool // a step has read it
	done    bool // no line is left
}

// foldASCII appends s to dst with the letters A to Z in lower case. Every other
// byte stays as it is, so it also works on text that is not UTF-8.
func foldASCII(dst, s []byte) []byte {
	for _, c := range s {
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		dst = append(dst, c)
	}
	return dst
}

// search is which lines a page wants, and in which direction it reads.
type search struct {
	needle []byte // folded; empty means any text
	errors bool   // only lines that logline.IsError accepts
	newest bool   // read newest first; otherwise oldest first
	lo, hi int64  // lo <= time < hi
	buf    []byte // for one folded line, used again for the next
}

// before reports whether a comes before b in the direction q reads.
func (q *search) before(a, b Cursor) bool {
	if q.newest {
		return newer(a, b)
	}
	return newer(b, a)
}

func (q *search) matches(text []byte) bool {
	if len(q.needle) > 0 {
		q.buf = foldASCII(q.buf[:0], text)
		if !bytes.Contains(q.buf, q.needle) {
			return false
		}
	}
	return !q.errors || logline.IsError(string(text))
}

// step reads the next lines of p, within the bounds and in the direction of q,
// and hands the position and text of each to line. The text is the driver's,
// gone with the next row. line must not use the store's connection.
func (s *Store) step(ctx context.Context, p *searchPair, q *search, line func(Cursor, []byte)) error {
	lines, size := 0, 0
	at := p.at
	full := func() bool { return lines >= searchStepLines || size >= searchStepBytes }
	// read closes its result before it returns, so the next query gets the
	// connection, or a line that waits to be stored does.
	read := func(query string, args ...any) error {
		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("store %s: %w", s.path, err)
		}
		defer rows.Close()
		for !full() && rows.Next() {
			var text sql.RawBytes
			if err := rows.Scan(&p.at.ID, &p.at.TS, &text); err != nil {
				return fmt.Errorf("store %s: %w", s.path, err)
			}
			lines, size = lines+1, size+len(text)
			line(p.at, text)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("store %s: %w", s.path, err)
		}
		return nil
	}
	tie, span := searchTieSQL, searchRangeSQL
	tieBound, from, to, more := q.lo, q.lo, at.TS, true
	if !q.newest {
		tie, span = searchOldestTieSQL, searchOldestRangeSQL
		tieBound, from, to = q.hi, at.TS, q.hi
		if at.ID != 0 { // later times only; there is none after the highest
			if more = at.TS < math.MaxInt64; more {
				from = at.TS + 1
			}
		}
	}
	if at.ID != 0 { // the rest of the time the last step ended in
		if err := read(tie, p.Name, p.Host, at.TS, at.ID, tieBound, searchStepLines); err != nil {
			return err
		}
	}
	if more && !full() {
		if err := read(span, p.Name, p.Host, from, to, searchStepLines-lines); err != nil {
			return err
		}
	}
	p.stepped, p.done = true, !full()
	return nil
}

// searchStep reads the next lines of p and appends those that q wants to found,
// with only their id, time and text.
func (s *Store) searchStep(ctx context.Context, p *searchPair, q *search, found []rowLine) ([]rowLine, error) {
	err := s.step(ctx, p, q, func(at Cursor, text []byte) {
		if q.matches(text) {
			found = append(found, rowLine{id: at.ID, ts: at.TS, l: logline.Line{Text: string(text)}})
		}
	})
	return found, err
}

// searchLines reads the other columns of the lines found, one short query each.
// A line that was deleted since it was found is left out.
func (s *Store) searchLines(ctx context.Context, found []rowLine) ([]logline.Line, error) {
	var out []logline.Line
	for _, r := range found {
		l := r.l
		var stream int64
		err := s.db.QueryRowContext(ctx, searchLineSQL, r.id).
			Scan(&l.Host, &l.Container, &stream, &l.ContainerID, &l.Image, &l.ComposeProject, &l.ComposeService)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("store %s: %w", s.path, err)
		}
		l.ID = r.id
		l.Time = time.Unix(0, r.ts).UTC()
		l.Stream = logstream.Stream(stream)
		out = append(out, l)
	}
	return out, nil
}

// Search returns up to n lines with start <= time < end whose text contains
// text, ignoring case for the letters A to Z, newest first in the order of
// BetweenNewest, and fewer when they are long (see PageBytes). An empty host or
// container means every one; a zero start or end means no bound. It reads for
// about 2 seconds at most, so a page may hold few lines, or none, while there
// are more: only more says whether there are. Pass the zero Cursor for the
// first page, then next for the one after. next is the last line returned, or
// the place up to which everything was searched. A cursor at or after end is
// ignored; one before start gives no lines.
func (s *Store) Search(ctx context.Context, host, container, text string, start, end time.Time, before Cursor, n int) (lines []logline.Line, next Cursor, more bool, err error) {
	return s.search(ctx, host, container, text, start, end, before, n, searchTime)
}

// search is Search with the time a page may read.
func (s *Store) search(ctx context.Context, host, container, text string, start, end time.Time, before Cursor, n int, allowed time.Duration) ([]logline.Line, Cursor, bool, error) {
	if n > 0 && text == "" {
		return nil, before, false, fmt.Errorf("store %s: nothing to search for", s.path)
	}
	q := &search{needle: foldASCII(nil, []byte(text)), newest: true}
	return s.page(ctx, q, host, container, start, end, before, n, allowed)
}

// Errors returns up to n lines with start <= time < end that logline.IsError
// accepts and, unless text is empty, that contain text as in Search. They come
// newest first in the order of BetweenNewest when newest is set, and otherwise
// oldest first in the order of Between. An empty host or container means every
// one; a zero start or end means no bound. It reads and pages as Search does:
// only more says whether there are more lines. A cursor outside the bounds does
// what it does in BetweenNewest or Between.
func (s *Store) Errors(ctx context.Context, host, container, text string, start, end time.Time, at Cursor, n int, newest bool) (lines []logline.Line, next Cursor, more bool, err error) {
	return s.errorsWithin(ctx, host, container, text, start, end, at, n, newest, searchTime)
}

// errorsWithin is Errors with the time a page may read.
func (s *Store) errorsWithin(ctx context.Context, host, container, text string, start, end time.Time, at Cursor, n int, newest bool, allowed time.Duration) ([]logline.Line, Cursor, bool, error) {
	q := &search{needle: foldASCII(nil, []byte(text)), errors: true, newest: newest}
	return s.page(ctx, q, host, container, start, end, at, n, allowed)
}

// page reads one page of the lines q wants, from before on. Every pair that has
// lines left is read for at least one step, so each page gets further than the
// last.
func (s *Store) page(ctx context.Context, q *search, host, container string, start, end time.Time, before Cursor, n int, allowed time.Duration) ([]logline.Line, Cursor, bool, error) {
	if n <= 0 {
		return nil, before, false, fmt.Errorf("store %s: n must be at least 1, got %d", s.path, n)
	}
	began := time.Now()
	q.lo, q.hi = nanos(start, math.MinInt64), nanos(end, math.MaxInt64)
	// Where every pair starts to read.
	var from Cursor
	if q.newest {
		from = Cursor{TS: q.hi}
		if before.ID != 0 && before.TS < from.TS {
			from = before
		}
	} else {
		from = Cursor{TS: q.lo}
		if before.ID != 0 && before.TS >= from.TS {
			from = before
		}
	}
	all, err := s.Containers(ctx, host)
	if err != nil {
		return nil, before, false, err
	}
	var pairs []*searchPair
	for _, c := range all {
		if container == "" || c.Name == container {
			pairs = append(pairs, &searchPair{Container: c, at: from})
		}
	}

	at := func(r rowLine) Cursor { return Cursor{TS: r.ts, ID: r.id} }
	var found []rowLine // the first matches so far, one page of them at most
	var frontier Cursor // no unread line comes before this
	var unfinished, cut, full bool
	for {
		// The pair whose unread lines come first.
		var p *searchPair
		stepped := true
		for _, c := range pairs {
			if c.done {
				continue
			}
			stepped = stepped && c.stepped
			if p == nil || q.before(c.at, p.at) {
				p = c
			}
		}
		if unfinished = p != nil; unfinished {
			frontier = p.at
		}
		size := textBytes(found)
		full = len(found) >= n || size >= PageBytes
		if !unfinished ||
			full && !q.before(frontier, at(found[len(found)-1])) ||
			stepped && time.Since(began) >= allowed {
			break
		}
		had := len(found)
		if found, err = s.searchStep(ctx, p, q, found); err != nil {
			return nil, before, false, err
		}
		if len(found) > had {
			sort.Slice(found, func(i, j int) bool { return q.before(at(found[i]), at(found[j])) })
			if kept := len(firstPage(found, n)); kept < len(found) {
				found, cut = slices.Delete(found, kept, len(found)), true
			}
		}
	}

	// A match past the frontier waits: a line not yet read may come before it.
	if unfinished {
		for len(found) > 0 && q.before(frontier, at(found[len(found)-1])) {
			found = found[:len(found)-1]
		}
		full = len(found) >= n || textBytes(found) >= PageBytes
	}
	next := before
	if len(found) > 0 {
		next = at(found[len(found)-1])
	}
	if unfinished && !full {
		next = frontier
	}
	lines, err := s.searchLines(ctx, found)
	if err != nil {
		return nil, before, false, err
	}
	return lines, next, unfinished || cut, nil
}
