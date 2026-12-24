package store

// A search has no text index to go by (ADR 0077): it reads the lines newest
// first and compares each one. The store has one connection, so it reads in
// short steps and holds nothing between them.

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

const searchLineSQL = `SELECT host, container, stream, container_id, image, compose_project, compose_service
FROM lines WHERE id = ?`

// newer reports whether a is nearer the newest end of the order than b. A
// position with ID 0 stands before every line of its time.
func newer(a, b Cursor) bool {
	return a.TS > b.TS || a.TS == b.TS && a.ID > b.ID
}

// searchPair is how far a search has read the lines of one pair: it has read
// every line, within its bounds, that is not older than at.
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

type search struct {
	needle []byte // folded
	lo     int64
	buf    []byte // for one folded line, used again for the next
}

// searchStep reads the next lines of p, newest first, and appends those that
// contain the text to found, with only their id, time and text.
func (s *Store) searchStep(ctx context.Context, p *searchPair, q *search, found []rowLine) ([]rowLine, error) {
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
			var text sql.RawBytes // the driver's bytes, gone with the next row
			if err := rows.Scan(&p.at.ID, &p.at.TS, &text); err != nil {
				return fmt.Errorf("store %s: %w", s.path, err)
			}
			lines, size = lines+1, size+len(text)
			q.buf = foldASCII(q.buf[:0], text)
			if bytes.Contains(q.buf, q.needle) {
				found = append(found, rowLine{id: p.at.ID, ts: p.at.TS, l: logline.Line{Text: string(text)}})
			}
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("store %s: %w", s.path, err)
		}
		return nil
	}
	if at.ID != 0 { // the rest of the time the last step ended in
		if err := read(searchTieSQL, p.Name, p.Host, at.TS, at.ID, q.lo, searchStepLines); err != nil {
			return nil, err
		}
	}
	if !full() {
		if err := read(searchRangeSQL, p.Name, p.Host, q.lo, at.TS, searchStepLines-lines); err != nil {
			return nil, err
		}
	}
	p.stepped, p.done = true, !full()
	return found, nil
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

// search is Search with the time a page may read. Every pair that has lines
// left is read for at least one step, so each page gets further than the last.
func (s *Store) search(ctx context.Context, host, container, text string, start, end time.Time, before Cursor, n int, allowed time.Duration) ([]logline.Line, Cursor, bool, error) {
	if n <= 0 {
		return nil, before, false, fmt.Errorf("store %s: n must be at least 1, got %d", s.path, n)
	}
	if text == "" {
		return nil, before, false, fmt.Errorf("store %s: nothing to search for", s.path)
	}
	began := time.Now()
	q := &search{needle: foldASCII(nil, []byte(text)), lo: nanos(start, math.MinInt64)}
	hi := Cursor{TS: nanos(end, math.MaxInt64)}
	if before.ID != 0 && before.TS < hi.TS {
		hi = before
	}
	all, err := s.Containers(ctx, host)
	if err != nil {
		return nil, before, false, err
	}
	var pairs []*searchPair
	for _, c := range all {
		if container == "" || c.Name == container {
			pairs = append(pairs, &searchPair{Container: c, at: hi})
		}
	}

	var found []rowLine // the newest matches so far, one page of them at most
	var frontier Cursor // no unread line is as new as this
	var unfinished, cut, full bool
	for {
		// The pair whose unread lines are the newest.
		var p *searchPair
		stepped := true
		for _, c := range pairs {
			if c.done {
				continue
			}
			stepped = stepped && c.stepped
			if p == nil || newer(c.at, p.at) {
				p = c
			}
		}
		if unfinished = p != nil; unfinished {
			frontier = p.at
		}
		size := textBytes(found)
		full = len(found) >= n || size >= PageBytes
		if !unfinished ||
			full && !newer(frontier, Cursor{TS: found[len(found)-1].ts, ID: found[len(found)-1].id}) ||
			stepped && time.Since(began) >= allowed {
			break
		}
		had := len(found)
		if found, err = s.searchStep(ctx, p, q, found); err != nil {
			return nil, before, false, err
		}
		if len(found) > had {
			sort.Slice(found, func(i, j int) bool {
				return newer(Cursor{TS: found[i].ts, ID: found[i].id}, Cursor{TS: found[j].ts, ID: found[j].id})
			})
			if kept := len(firstPage(found, n)); kept < len(found) {
				found, cut = slices.Delete(found, kept, len(found)), true
			}
		}
	}

	// A match older than the frontier waits: a line not yet read may come before it.
	if unfinished {
		for len(found) > 0 && newer(frontier, Cursor{TS: found[len(found)-1].ts, ID: found[len(found)-1].id}) {
			found = found[:len(found)-1]
		}
		full = len(found) >= n || textBytes(found) >= PageBytes
	}
	next := before
	if len(found) > 0 {
		next = Cursor{TS: found[len(found)-1].ts, ID: found[len(found)-1].id}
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
