package store

// The counts of error lines (ADR 0082). The store keeps no mark with a line, so
// counting means reading lines and asking logline.IsError about each. To read
// little, it keeps one record in memory per pair, with the number of error
// lines in each hour of about the last day. Storing and deleting keep the
// records right, CountErrors fills them from the file, and ErrorsSince reads
// only what they don't cover. adding guards them.

import (
	"context"
	"math"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
)

const (
	// recordHours is how many hours a record counts: the current one, the 24
	// before it, and one ahead for clocks that differ.
	recordHours = 26
	// countTime is how long one request for counts reads.
	countTime = 500 * time.Millisecond

	hourNanos = int64(time.Hour)
)

// hourOf is the number of the hour that the time ts, in Unix nanoseconds, is in.
func hourOf(ts int64) int64 {
	h := ts / hourNanos
	if ts%hourNanos < 0 {
		h--
	}
	return h
}

// firstHour is the number of the first hour that starts at or after ts.
func firstHour(ts int64) int64 {
	h := ts / hourNanos
	if ts%hourNanos > 0 {
		h++
	}
	return h
}

// record holds the error lines of one pair, counted by hour.
type record struct {
	// counts is exact for the hours from <= h < end, once done is set. end is
	// the current hour plus 2, and from is never below end-recordHours and
	// never above end.
	from, end int64
	counts    [recordHours]int64
	later     bool  // an error line at or past end was seen
	seen      int64 // the latest time the clock has shown, in Unix nanoseconds

	// Filling counts the lines with an id up to top, newest first, and has got
	// to at. Those stored later are counted as they are stored.
	top  int64
	at   Cursor
	done bool
}

// count adds an error line of the hour h.
func (r *record) count(h int64) {
	switch {
	case h >= r.end:
		r.later = true
	case h >= r.from:
		r.counts[slot(h)]++
	}
}

// slot is where the count of the hour h is.
func slot(h int64) int64 { return (h%recordHours + recordHours) % recordHours }

// move brings r to the time now, and reports false when it has to be filled
// again: the clock went back by an hour or more, or an hour with errors that
// were not counted came in.
func (r *record) move(now int64) bool {
	if now <= r.seen-hourNanos {
		return false
	}
	r.seen = max(r.seen, now)
	end := hourOf(now) + 2
	if end <= r.end {
		return true
	}
	if r.later {
		return false
	}
	for h := max(r.end, end-recordHours); h < end; h++ {
		r.counts[slot(h)] = 0
	}
	r.end, r.from = end, max(r.from, end-recordHours)
	return true
}

// record returns the record of c, moved to now, or nil if there is none. It is
// called with adding held, as are the other methods that use records.
func (s *Store) record(c Container, now time.Time) *record {
	r := s.records[c]
	if r != nil && !r.move(now.UnixNano()) {
		delete(s.records, c)
		return nil
	}
	return r
}

// note counts the lines just stored; ids has 0 for those that were not.
func (s *Store) note(lines []logline.Line, ids []int64) {
	if len(s.records) == 0 {
		return
	}
	now := s.now()
	for i, l := range lines {
		if ids[i] == 0 {
			continue
		}
		if r := s.record(Container{Host: l.Host, Name: l.Container}, now); r != nil && logline.IsError(l.Text) {
			r.count(hourOf(l.Time.UnixNano()))
		}
	}
}

// lose says that lines of c of the hour h or earlier are about to be deleted.
// Its record no longer covers those hours. A record that would have none left,
// because h is past its last, is dropped and filled again.
func (s *Store) lose(c Container, h int64, now time.Time) {
	r := s.record(c, now)
	switch {
	case r == nil:
	case h >= r.end:
		delete(s.records, c)
	default:
		r.from = max(r.from, h+1)
	}
}

// startRecord returns the record of c, and makes an empty one if there is none.
func (s *Store) startRecord(c Container) *record {
	s.adding.Lock()
	defer s.adding.Unlock()
	now := s.now()
	if r := s.record(c, now); r != nil {
		return r
	}
	end := hourOf(now.UnixNano()) + 2
	r := &record{from: end - recordHours, end: end, seen: now.UnixNano(), top: s.last, at: Cursor{TS: math.MaxInt64}}
	s.records[c] = r
	return r
}

// fillStep reads the next lines of c into r, and reports whether there are more
// to read. It gives up on a record that was dropped meanwhile.
func (s *Store) fillStep(ctx context.Context, c Container, r *record) (bool, error) {
	s.adding.Lock()
	defer s.adding.Unlock()
	if s.record(c, s.now()) != r || r.done {
		return false, nil
	}
	p := &searchPair{Container: c, at: r.at}
	q := &search{newest: true, lo: r.from * hourNanos}
	err := s.step(ctx, p, q, func(at Cursor, text []byte) {
		// The id of a line is in its position.
		if at.ID <= r.top && logline.IsError(string(text)) {
			r.count(hourOf(at.TS))
		}
	})
	if err != nil {
		delete(s.records, c) // it may have counted a part of the step
		return false, err
	}
	r.at, r.done = p.at, p.done
	return !r.done, nil
}

// CountErrors makes one pass over the records: it removes those of pairs that
// have no lines left, and fills every pair's record that is not filled, newest
// lines first. It works in short steps, so lines are stored meanwhile.
func (s *Store) CountErrors(ctx context.Context) error {
	pairs, err := s.Containers(ctx, "")
	if err != nil {
		return err
	}
	there := make(map[Container]bool, len(pairs))
	for _, c := range pairs {
		there[c] = true
	}
	s.adding.Lock()
	for c := range s.records {
		if !there[c] {
			delete(s.records, c)
		}
	}
	s.adding.Unlock()
	for _, c := range pairs {
		r := s.startRecord(c)
		for more := true; more; {
			if more, err = s.fillStep(ctx, c, r); err != nil {
				return err
			}
		}
	}
	return nil
}

// ContainerErrors is the number of error lines of one container on one host.
// Errors is 0, and Known false, when the lines could not all be read in time.
type ContainerErrors struct {
	Container
	Errors int64
	Known  bool
}

// ErrorsSince counts, for each pair that Containers lists for host, the stored
// lines with time >= since that logline.IsError accepts. A zero since means no
// lower bound. It reads for about half a second at most; a pair it could not
// finish is not Known.
func (s *Store) ErrorsSince(ctx context.Context, host string, since time.Time) ([]ContainerErrors, error) {
	return s.errorsSince(ctx, host, since, countTime)
}

// countRange is a part of one pair's lines that its record does not cover.
type countRange struct {
	pair int
	searchPair
	q search
}

// errorsSince is ErrorsSince with the time it may read.
func (s *Store) errorsSince(ctx context.Context, host string, since time.Time, allowed time.Duration) ([]ContainerErrors, error) {
	began := time.Now()
	pairs, err := s.Containers(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(pairs) == 0 {
		return nil, nil
	}
	lo := nanos(since, math.MinInt64)
	out := make([]ContainerErrors, len(pairs))
	var left []*countRange
	read := func(pair int, from, to int64) {
		left = append(left, &countRange{
			pair:       pair,
			searchPair: searchPair{Container: pairs[pair], at: Cursor{TS: to}},
			q:          search{newest: true, lo: from},
		})
	}
	// The whole hours from the records, and what they leave to read.
	s.adding.Lock()
	now := s.now()
	for i, c := range pairs {
		out[i] = ContainerErrors{Container: c, Known: true}
		r := s.record(c, now)
		if r == nil || !r.done {
			read(i, lo, math.MaxInt64)
			continue
		}
		first := max(r.from, firstHour(lo))
		if first >= r.end {
			read(i, lo, math.MaxInt64)
			continue
		}
		for h := first; h < r.end; h++ {
			out[i].Errors += r.counts[slot(h)]
		}
		if lo < first*hourNanos {
			read(i, lo, first*hourNanos)
		}
		read(i, max(lo, r.end*hourNanos), math.MaxInt64)
	}
	s.adding.Unlock()

	// Read them a step each in turn: every one gets at least one.
	for first := true; len(left) > 0 && (first || time.Since(began) < allowed); first = false {
		more := left[:0]
		for _, c := range left {
			if !first && time.Since(began) >= allowed {
				more = append(more, c)
				continue
			}
			err := s.step(ctx, &c.searchPair, &c.q, func(_ Cursor, text []byte) {
				if logline.IsError(string(text)) {
					out[c.pair].Errors++
				}
			})
			if err != nil {
				return nil, err
			}
			if !c.done {
				more = append(more, c)
			}
		}
		left = more
	}
	for _, c := range left {
		out[c.pair].Errors, out[c.pair].Known = 0, false
	}
	return out, nil
}
