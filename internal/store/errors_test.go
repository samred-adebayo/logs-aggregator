package store

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
)

const jsonError = `{"level":"error","msg":"x"}`

// at sets the store's clock. It is called while nothing else uses the store.
func at(s *Store, now time.Time) { s.now = func() time.Time { return now } }

func hours(n int) time.Time { return t0.Add(time.Duration(n) * time.Hour) }

func count(t testing.TB, s *Store) {
	t.Helper()
	if err := s.CountErrors(bg); err != nil {
		t.Fatal(err)
	}
}

// plainCount is the test's own count of the stored lines: it reads them all.
func plainCount(t testing.TB, s *Store, host string, since time.Time) []ContainerErrors {
	t.Helper()
	pairs, err := s.Containers(bg, host)
	if err != nil {
		t.Fatal(err)
	}
	var out []ContainerErrors
	for _, p := range pairs {
		rows, err := s.db.QueryContext(bg, "SELECT ts, text FROM lines WHERE container = ? AND host = ?", p.Name, p.Host)
		if err != nil {
			t.Fatal(err)
		}
		c := ContainerErrors{Container: p, Known: true}
		for rows.Next() {
			var ts int64
			var text []byte
			if err := rows.Scan(&ts, &text); err != nil {
				t.Fatal(err)
			}
			if (since.IsZero() || !time.Unix(0, ts).Before(since)) && logline.IsError(string(text)) {
				c.Errors++
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		out = append(out, c)
	}
	return out
}

// same compares every answer for these times with a plain count.
func same(t testing.TB, s *Store, what string, times ...time.Time) {
	t.Helper()
	for _, since := range times {
		got, err := s.errorsSince(bg, "", since, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if want := plainCount(t, s, "", since); !slices.Equal(got, want) {
			t.Fatalf("%s, since %s: got %+v, want %+v", what, since.Format(time.RFC3339Nano), got, want)
		}
	}
}

// around gives each time and the ones 1 ns before and after it, and no bound.
func around(times ...time.Time) []time.Time {
	out := []time.Time{{}}
	for _, x := range times {
		out = append(out, x.Add(-1), x, x.Add(1))
	}
	return out
}

func everyHour(from, to int) []time.Time {
	var out []time.Time
	for h := from; h <= to; h++ {
		out = append(out, hours(h))
	}
	return around(out...)
}

func errLine(host, c string, ts time.Time) logline.Line { return ln(host, c, ts, jsonError) }

// recordCount says how many records there are, and how many of them are filled.
func recordCount(s *Store) (all, done int) {
	s.adding.Lock()
	defer s.adding.Unlock()
	for _, r := range s.records {
		if r.done {
			done++
		}
	}
	return len(s.records), done
}

func wantRecords(t *testing.T, s *Store, n int) {
	t.Helper()
	if all, done := recordCount(s); all != n || done != n {
		t.Fatalf("%d records, %d filled; want %d", all, done, n)
	}
}

func TestErrorsSince(t *testing.T) {
	for _, filled := range []bool{false, true} {
		s, _ := openTemp(t)
		at(s, hours(10))
		stderr := ln("a", "web", hours(9), "plain words on stderr")
		stderr.Stream = logstream.Stderr
		appendAll(t, s, []logline.Line{
			stderr,
			errLine("a", "web", hours(9).Add(time.Minute)),
			errLine("b", "web", hours(8)),
			errLine("b", "web", hours(9)),
			ln("a", "db", hours(9), "all is well"),
		})
		if filled {
			count(t, s)
			wantRecords(t, s, 3)
		}
		row := func(host, c string, n int64) ContainerErrors {
			return ContainerErrors{Container: Container{Host: host, Name: c}, Errors: n, Known: true}
		}
		for _, tc := range []struct {
			name, host string
			since      time.Time
			want       []ContainerErrors
		}{
			{"all", "", hours(0), []ContainerErrors{row("a", "db", 0), row("a", "web", 1), row("b", "web", 2)}},
			{"one host", "b", hours(0), []ContainerErrors{row("b", "web", 2)}},
			{"a line at since", "", hours(9), []ContainerErrors{row("a", "db", 0), row("a", "web", 1), row("b", "web", 1)}},
			{"just after it", "", hours(9).Add(time.Minute + 1), []ContainerErrors{row("a", "db", 0), row("a", "web", 0), row("b", "web", 0)}},
			{"no such host", "c", hours(0), nil},
		} {
			got, err := s.ErrorsSince(bg, tc.host, tc.since)
			if err != nil || !slices.Equal(got, tc.want) {
				t.Errorf("filled %t, %s: %+v, %v; want %+v", filled, tc.name, got, err, tc.want)
			}
		}
	}
}

// randomLines makes lines over 40 hours from t0, many of them errors.
func randomLines(rng *rand.Rand, n int) []logline.Line {
	var ls []logline.Line
	for i := range n {
		host, c := []string{"a", "b"}[rng.IntN(2)], []string{"web", "db", "api"}[rng.IntN(3)]
		ts := t0.Add(time.Duration(rng.Int64N(int64(40 * time.Hour))))
		if i%5 == 0 {
			ts = hours(rng.IntN(40)) // exactly on an hour
		}
		text := []string{jsonError, "ERROR no", "fine"}[rng.IntN(3)]
		ls = append(ls, ln(host, c, ts, text))
	}
	return ls
}

func TestErrorsSinceMatchesPlainCount(t *testing.T) {
	s, _ := openTemp(t)
	at(s, hours(36).Add(30*time.Minute)) // some lines are in the future
	rng := rand.New(rand.NewPCG(82, 1))
	appendAll(t, s, randomLines(rng, 3000))
	times := append(everyHour(0, 41), hours(5).Add(17*time.Minute), hours(30).Add(time.Second), hours(100),
		time.Date(1500, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC))
	same(t, s, "no records", times...)
	count(t, s)
	wantRecords(t, s, 6)
	same(t, s, "filled", times...)
	// Late lines, after the records were filled.
	if err := s.Append(randomLines(rng, 500)...); err != nil {
		t.Fatal(err)
	}
	same(t, s, "after more lines", times...)
}

func TestErrorsSinceOutOfTime(t *testing.T) {
	s, _ := openTemp(t)
	at(s, hours(10))
	var ls []logline.Line
	for i := range 2500 {
		ls = append(ls, errLine("h", "big", hours(1).Add(time.Duration(i))))
	}
	appendAll(t, s, append(ls, errLine("h", "small", hours(1))))
	got, err := s.errorsSince(bg, "", hours(0), 0)
	want := []ContainerErrors{
		{Container: Container{Host: "h", Name: "big"}},
		{Container: Container{Host: "h", Name: "small"}, Errors: 1, Known: true},
	}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("got %+v, %v; want %+v", got, err, want)
	}
	// Filled records need no reading for whole hours.
	count(t, s)
	got, err = s.errorsSince(bg, "", hours(0), 0)
	if err != nil || len(got) != 2 || !got[0].Known || got[0].Errors != 2500 {
		t.Errorf("filled: %+v, %v", got, err)
	}
}

func TestErrorCountsWhileFilling(t *testing.T) {
	web := Container{Host: "h", Name: "web"}
	for _, del := range []bool{false, true} {
		s, _ := openTemp(t)
		at(s, hours(10))
		var ls []logline.Line
		for i := range 3000 {
			ls = append(ls, errLine("h", "web", hours(2).Add(time.Duration(i)*10*time.Second)))
		}
		appendAll(t, s, ls)
		r := s.startRecord(web)
		more, err := s.fillStep(bg, web, r)
		if err != nil || !more {
			t.Fatalf("first step: more %t, %v", more, err)
		}
		if del {
			// Lines not read yet go.
			if n, err := s.DeleteBefore(bg, hours(3).Add(time.Minute)); err != nil || n == 0 {
				t.Fatalf("deleted %d, %v", n, err)
			}
		} else if err := s.Append(
			errLine("h", "web", hours(9).Add(time.Minute)),     // newer than the place reached
			errLine("h", "web", hours(2).Add(time.Nanosecond)), // older
		); err != nil {
			t.Fatal(err)
		}
		for steps := 1; more; steps++ {
			if more, err = s.fillStep(bg, web, r); err != nil || steps > 10 {
				t.Fatalf("step %d: %v", steps, err)
			}
		}
		wantRecords(t, s, 1)
		same(t, s, fmt.Sprint("delete ", del), everyHour(0, 11)...)
	}
}

func TestErrorCountsRepeat(t *testing.T) {
	s, _ := openTemp(t)
	at(s, hours(2))
	l := errLine("h", "web", hours(1))
	l.Occurrence = 1
	appendAll(t, s, []logline.Line{l})
	count(t, s)
	for range 3 {
		if err := s.Append(l); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ErrorsSince(bg, "", hours(0))
	if err != nil || len(got) != 1 || got[0].Errors != 1 {
		t.Errorf("got %+v, %v", got, err)
	}
}

// errorsEveryTenMinutes is one error every 10 minutes from hour 0 to hour n,
// for two containers.
func errorsEveryTenMinutes(n int) []logline.Line {
	var ls []logline.Line
	for i := range n * 6 {
		ts := t0.Add(time.Duration(i) * 10 * time.Minute)
		ls = append(ls, errLine("h", "web", ts), errLine("h", "db", ts))
	}
	return ls
}

func TestErrorCountsAfterDelete(t *testing.T) {
	for _, cutoff := range []time.Time{hours(5).Add(25 * time.Minute), hours(5), hours(20).Add(5 * time.Minute), hours(30)} {
		s, _ := openTemp(t)
		at(s, hours(20))
		appendAll(t, s, errorsEveryTenMinutes(21))
		count(t, s)
		if _, err := s.DeleteBefore(bg, cutoff); err != nil {
			t.Fatal(err)
		}
		what := "DeleteBefore " + cutoff.Format(time.TimeOnly)
		same(t, s, what, everyHour(0, 22)...)
		// A line stored into an hour that lost lines.
		if err := s.Append(errLine("h", "web", cutoff.Add(-time.Minute)), errLine("h", "web", cutoff.Add(time.Minute))); err != nil {
			t.Fatal(err)
		}
		same(t, s, what+", then a line", everyHour(0, 22)...)
		count(t, s)
		same(t, s, what+", after a pass", everyHour(0, 22)...)
	}

	// By size: the lines stored first go, whatever their time.
	for _, first := range []int{18, 40} { // 40 is beyond the record
		s, _ := openTemp(t)
		at(s, hours(20))
		base, err := s.Used(bg)
		if err != nil {
			t.Fatal(err)
		}
		var ls []logline.Line
		for i := range 3000 {
			ls = append(ls, errLine("h", "web", hours(first).Add(time.Duration(i)*time.Second)))
		}
		for i := range 3000 {
			ls = append(ls, errLine("h", "web", hours(3).Add(time.Duration(i)*time.Second)))
		}
		appendAll(t, s, ls)
		count(t, s)
		used, err := s.Used(bg)
		if err != nil {
			t.Fatal(err)
		}
		n, err := s.DeleteOldest(bg, base+(used-base)*3/4)
		if err != nil || n == 0 || n >= 3000 {
			t.Fatalf("deleted %d, %v", n, err)
		}
		what := fmt.Sprint("DeleteOldest from hour ", first)
		times := append(everyHour(0, 21), everyHour(39, 42)...)
		same(t, s, what, times...)
		if err := s.Append(errLine("h", "web", hours(first).Add(time.Millisecond))); err != nil {
			t.Fatal(err)
		}
		same(t, s, what+", then a line", times...)
		count(t, s)
		same(t, s, what+", after a pass", times...)
	}
}

func TestErrorCountsClock(t *testing.T) {
	s, _ := openTemp(t)
	at(s, hours(30))
	appendAll(t, s, errorsEveryTenMinutes(31))
	count(t, s)
	now := 30
	for _, step := range []int{1, 5, -3, 100} {
		now += step
		at(s, hours(now))
		what := fmt.Sprint("clock ", step)
		times := append(everyHour(now-30, now+2), hours(0))
		same(t, s, what, times...)
		if err := s.Append(errLine("h", "web", hours(now).Add(time.Minute))); err != nil {
			t.Fatal(err)
		}
		same(t, s, what+", then a line", times...)
		count(t, s)
		wantRecords(t, s, 2)
		same(t, s, what+", after a pass", times...)
	}

	// A line far in the future: it counts, and leaves the present where it is.
	s, _ = openTemp(t)
	at(s, hours(10))
	appendAll(t, s, []logline.Line{errLine("h", "web", hours(9))})
	count(t, s)
	far := hours(14).Add(time.Minute)
	if err := s.Append(errLine("h", "web", far)); err != nil {
		t.Fatal(err)
	}
	times := append(everyHour(8, 16), far)
	same(t, s, "a line in the future", times...)
	s.adding.Lock()
	r := s.records[Container{Host: "h", Name: "web"}]
	if now := hours(10).Unix() / 3600; r == nil || r.end != now+2 || r.from != now-24 {
		t.Errorf("record %+v", r)
	}
	s.adding.Unlock()
	for _, h := range []int{11, 12, 13, 14, 15, 40} {
		at(s, hours(h))
		same(t, s, fmt.Sprint("at hour ", h), times...)
		count(t, s)
		same(t, s, fmt.Sprint("at hour ", h, " after a pass"), times...)
	}
}

func TestErrorCountsAfterReopen(t *testing.T) {
	s, path := openTemp(t)
	appendAll(t, s, errorsEveryTenMinutes(5))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	at(s, hours(5))
	count(t, s)
	wantRecords(t, s, 2)
	same(t, s, "reopened", everyHour(0, 6)...)
	if err := s.Append(errLine("h", "web", hours(5))); err != nil {
		t.Fatal(err)
	}
	same(t, s, "one more line", everyHour(0, 6)...)
}

func TestErrorCountsBounded(t *testing.T) {
	s, _ := openTemp(t)
	at(s, hours(10))
	var ls []logline.Line
	for i := range 10000 {
		ts := hours(1 + i%9).Add(time.Duration(i))
		ls = append(ls, errLine("h", []string{"a", "b", "c"}[i%3], ts))
	}
	appendAll(t, s, ls)
	count(t, s)
	count(t, s)
	wantRecords(t, s, 3)
	if _, err := s.db.Exec("DELETE FROM lines WHERE container = 'b'"); err != nil {
		t.Fatal(err)
	}
	count(t, s)
	wantRecords(t, s, 2)
}

// Both sizes have the same 500 lines in the hour of since; the rest are in
// later, whole hours.
func TestErrorsSinceReadsFewPages(t *testing.T) {
	cost := func(n int) (whole, part int) {
		s, _ := openTemp(t)
		at(s, hours(20))
		var ls []logline.Line
		for i := range n {
			ts := hours(2).Add(time.Duration(i) * time.Second)
			if i >= 500 {
				ts = hours(3 + i%10).Add(time.Duration(i))
			}
			ls = append(ls, errLine("h", "web", ts))
		}
		appendAll(t, s, ls)
		count(t, s)
		read := func(since time.Time, want int) int {
			before := pagesRead(t, s)
			got, err := s.ErrorsSince(bg, "", since)
			pages := pagesRead(t, s) - before
			if err != nil || len(got) != 1 || !got[0].Known || got[0].Errors != int64(want) {
				t.Fatalf("%d lines: %+v, %v; want %d", n, got, err, want)
			}
			return pages
		}
		return read(hours(3), n-500), read(hours(2).Add(time.Nanosecond), n-1)
	}
	s1, s2 := cost(10000)
	l1, l2 := cost(100000)
	t.Logf("pages read, 10000 vs 100000 lines: whole hour %d vs %d, off it %d vs %d", s1, l1, s2, l2)
	if s1 == 0 || s2 == 0 || l1 >= 3*s1 || l2 >= 3*s2 {
		t.Errorf("pages read grow with the store: %d then %d, %d then %d", s1, l1, s2, l2)
	}
}

func TestSendDuringCount(t *testing.T) {
	s, _ := openTemp(t)
	at(s, hours(1))
	fill(t, s, 100000, hours(0))
	done := make(chan struct{})
	var countErr error
	go func() {
		defer close(done)
		countErr = s.CountErrors(bg)
	}()
	// Wait for the first record, so that filling has begun.
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Microsecond) {
		if all, _ := recordCount(s); all > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("filling never began")
		}
	}
	sent, during := 0, 0
	for finished := false; !finished; {
		select {
		case <-done:
			finished = true
		default:
		}
		if err := s.Send(errLine("hs", "sent", hours(0).Add(time.Duration(sent)))); err != nil {
			t.Fatal(err)
		}
		sent++
		if !finished {
			select {
			case <-done:
			default:
				during++
			}
		}
	}
	if countErr != nil {
		t.Fatal(countErr)
	}
	t.Logf("sends finished while filling: %d", during)
	if during < 10 {
		t.Errorf("only %d sends finished while filling", during)
	}
	count(t, s)
	same(t, s, "after", hours(0))
}

func TestErrorCountsCancelled(t *testing.T) {
	s, _ := openTemp(t)
	appendAll(t, s, []logline.Line{errLine("h", "web", t0)})
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if err := s.CountErrors(ctx); err == nil {
		t.Error("no error for a cancelled context")
	}
	if err := s.Send(errLine("h", "web", t0.Add(1))); err != nil {
		t.Errorf("Send after a cancelled count: %v", err)
	}
}

// errorsAll pages through the errors until there is no more. Each page that
// says there is more must give a cursor further on than the one before.
func errorsAll(t testing.TB, s *Store, host, c, text string, start, end time.Time, n int, newest bool, allowed time.Duration) (all []logline.Line, pages int) {
	t.Helper()
	var cur Cursor
	for pages = 1; pages <= 20000; pages++ {
		got, next, more, err := s.errorsWithin(bg, host, c, text, start, end, cur, n, newest, allowed)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) > n {
			t.Fatalf("%d lines in a page of %d", len(got), n)
		}
		all = append(all, got...)
		if !more {
			return all, pages
		}
		a, b := cur, next
		if newest {
			a, b = next, cur
		}
		if next.ID < 1 || cur.ID != 0 && !(a.TS < b.TS || a.TS == b.TS && a.ID < b.ID) {
			t.Fatalf("page %d: cursor %+v after %+v", pages, next, cur)
		}
		cur = next
	}
	t.Fatal("too many pages")
	return nil, 0
}

func TestErrorsMatchesPlainFilter(t *testing.T) {
	rng := rand.New(rand.NewPCG(82, 2))
	s, _ := openTemp(t)
	pairs := []struct {
		host, c string
		lines   int
	}{
		{"a", "web", 3500}, {"b", "web", 3200}, {"a", "db", 900}, {"b", "db", 40}, {"c", "cache", 3}, {"a", "api", 1200},
	}
	var ls []logline.Line
	for _, p := range pairs {
		for i := range p.lines {
			// 300 distinct times, so most lines share theirs with others.
			text := fmt.Sprint("line ", i)
			if rng.IntN(100) == 0 || p.lines < 100 && i%2 == 0 {
				text = "ERROR " + []string{"Needle", "needle", "other"}[rng.IntN(3)] + " " + text
			} else if rng.IntN(100) == 0 {
				text = "needle " + text
			}
			ls = append(ls, ln(p.host, p.c, t0.Add(time.Duration(rng.IntN(300))*time.Second), text))
		}
	}
	rng.Shuffle(len(ls), func(i, j int) { ls[i], ls[j] = ls[j], ls[i] })
	appendAll(t, s, ls)

	for _, w := range []struct {
		host, c    string
		start, end time.Time
	}{
		{},
		{host: "a"},
		{c: "web"},
		{host: "b", c: "db"},
		{start: t0.Add(40 * time.Second), end: t0.Add(200 * time.Second)},
	} {
		for _, text := range []string{"", "nEEdle"} {
			for _, newest := range []bool{false, true} {
				var want []logline.Line
				for _, l := range ls {
					if (w.host == "" || l.Host == w.host) && (w.c == "" || l.Container == w.c) &&
						(w.start.IsZero() || !l.Time.Before(w.start)) && (w.end.IsZero() || l.Time.Before(w.end)) &&
						strings.HasPrefix(l.Text, "ERROR ") && strings.Contains(plainFold(l.Text), plainFold(text)) {
						want = append(want, l)
					}
				}
				slices.SortFunc(want, func(a, b logline.Line) int {
					c := a.Time.Compare(b.Time)
					if c == 0 {
						c = int(a.ID - b.ID)
					}
					if newest {
						return -c
					}
					return c
				})
				if len(want) == 0 {
					t.Fatalf("%+v: nothing to find", w)
				}
				for _, n := range []int{1, 7, 1000} {
					for _, allowed := range []time.Duration{0, time.Hour} {
						got, pages := errorsAll(t, s, w.host, w.c, text, w.start, w.end, n, newest, allowed)
						if !slices.Equal(got, want) {
							i := 0
							for i < len(got) && i < len(want) && got[i] == want[i] {
								i++
							}
							t.Fatalf("%+v, %q, newest %t, n=%d, time %s: %d lines, want %d; first difference at %d (%d pages)", w, text, newest, n, allowed, len(got), len(want), i, pages)
						}
					}
				}
			}
		}
	}
}

func TestErrorsBounds(t *testing.T) {
	s, _ := openTemp(t)
	var ls []logline.Line
	for i := range 5 {
		ls = append(ls, ln("a", "web", hours(i), fmt.Sprint("ERROR x", i)), ln("a", "web", hours(i), "fine"))
	}
	appendAll(t, s, ls)
	cur := func(i int) Cursor { return Cursor{TS: ls[2*i].Time.UnixNano(), ID: ls[2*i].ID} }
	far := time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC)
	long := time.Date(1500, 1, 1, 0, 0, 0, 0, time.UTC)
	none := time.Time{}
	for _, tc := range []struct {
		name       string
		start, end time.Time
		at         Cursor
		newest     bool
		want       string
	}{
		{"oldest, no bounds", none, none, Cursor{}, false, "01234"},
		{"newest, no bounds", none, none, Cursor{}, true, "43210"},
		{"oldest, bounds", hours(1), hours(3), Cursor{}, false, "12"},
		{"newest, bounds", hours(1), hours(3), Cursor{}, true, "21"},
		{"oldest, far bounds", long, far, Cursor{}, false, "01234"},
		{"newest, far bounds", long, far, Cursor{}, true, "43210"},
		{"oldest, cursor before start", hours(2), none, cur(0), false, "234"},
		{"oldest, cursor at start", hours(2), none, cur(2), false, "34"},
		{"oldest, cursor in range", none, none, cur(1), false, "234"},
		{"oldest, cursor at end", none, hours(3), cur(3), false, ""},
		{"oldest, cursor after end", none, hours(2), cur(4), false, ""},
		{"oldest, the highest cursor", none, none, Cursor{TS: 1<<63 - 1, ID: 1}, false, ""},
		{"oldest, the lowest cursor", none, none, Cursor{TS: -1 << 63, ID: 1}, false, "01234"},
		{"newest, cursor before start", hours(4), none, cur(3), true, ""},
		{"newest, cursor at start", hours(3), none, cur(3), true, ""},
		{"newest, cursor in range", none, none, cur(3), true, "210"},
		{"newest, cursor at end", none, hours(3), cur(3), true, "210"},
		{"newest, cursor after end", none, hours(2), cur(4), true, "10"},
		{"oldest, start after end", hours(3), hours(1), Cursor{}, false, ""},
		{"newest, start after end", hours(3), hours(1), Cursor{}, true, ""},
	} {
		got, _, more, err := s.Errors(bg, "", "", "", tc.start, tc.end, tc.at, 100, tc.newest)
		var seen string
		for _, l := range got {
			seen += strings.TrimPrefix(l.Text, "ERROR x")
		}
		if err != nil || more || seen != tc.want {
			t.Errorf("%s: %q, more %t, %v; want %q", tc.name, seen, more, err, tc.want)
		}
	}
	for _, n := range []int{0, -1} {
		if _, _, _, err := s.Errors(bg, "", "", "", none, none, Cursor{}, n, false); err == nil {
			t.Errorf("n=%d: no error", n)
		}
	}
}

func TestErrorsEndsEarly(t *testing.T) {
	s, _ := openTemp(t)
	var ls []logline.Line
	for i := range 5000 {
		ls = append(ls, ln("h", []string{"web", "db"}[i%2], t0.Add(time.Duration(i)*time.Second), "fine"))
	}
	ls[0].Text, ls[4999].Text = jsonError, jsonError
	appendAll(t, s, ls)
	for _, newest := range []bool{false, true} {
		got, pages := errorsAll(t, s, "", "", "", time.Time{}, time.Time{}, 100, newest, 0)
		// 2,500 lines in each of two containers, 1,000 a step.
		if len(got) != 2 || pages != 3 {
			t.Errorf("newest %t: %d lines in %d pages, want 2 in 3", newest, len(got), pages)
		}
		first, _, more, err := s.errorsWithin(bg, "", "", "", time.Time{}, time.Time{}, Cursor{}, 100, newest, 0)
		if err != nil || !more || len(first) != 1 {
			t.Errorf("newest %t: first page has %d lines, more %t, %v", newest, len(first), more, err)
		}
		if _, _, more, err := s.Errors(bg, "", "", "", time.Time{}, time.Time{}, Cursor{}, 100, newest); err != nil || more {
			t.Errorf("Errors: more %t, %v", more, err)
		}
	}
}

func TestErrorsReadsFewPages(t *testing.T) {
	for _, newest := range []bool{false, true} {
		cost := func(n int) (first, second int) {
			s, _ := openTemp(t)
			fill(t, s, n, t0)
			read := func(cur Cursor) (Cursor, int) {
				before := pagesRead(t, s)
				_, next, more, err := s.errorsWithin(bg, "h0", "web", "", time.Time{}, time.Time{}, cur, 10, newest, 0)
				if err != nil || !more {
					t.Fatalf("more %t, %v", more, err)
				}
				return next, pagesRead(t, s) - before
			}
			cur, first := read(Cursor{})
			_, second = read(cur)
			return
		}
		s1, s2 := cost(10000)
		l1, l2 := cost(100000)
		t.Logf("newest %t, pages read, 10000 vs 100000 lines: first page %d vs %d, next page %d vs %d", newest, s1, l1, s2, l2)
		if s1 == 0 || s2 == 0 || l1 >= 3*s1 || l2 >= 3*s2 {
			t.Errorf("pages read grow with the store: %d then %d, %d then %d", s1, l1, s2, l2)
		}
	}
}

// The read before DeleteOldest stops at the lines about to go.
func TestErrorCountsAfterDeleteReadsFewPages(t *testing.T) {
	cost := func(n int) int {
		s, _ := openTemp(t)
		fill(t, s, n, t0)
		before := pagesRead(t, s)
		rows, err := s.db.QueryContext(bg, trimNewestSQL, deleteBatch)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		newest := map[string]int64{}
		for rows.Next() {
			var c, h string
			var ts int64
			if err := rows.Scan(&c, &h, &ts); err != nil {
				t.Fatal(err)
			}
			newest[h+"/"+c] = ts
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
		if len(newest) != 2 || newest["h0/web"] != t0.UnixNano() {
			t.Fatalf("got %v", newest)
		}
		return pagesRead(t, s) - before
	}
	small, large := cost(10000), cost(100000)
	t.Logf("pages read: 10000 lines = %d, 100000 lines = %d", small, large)
	if small == 0 || large >= 3*small {
		t.Errorf("pages read grow with the table: %d then %d", small, large)
	}
}

// BenchmarkErrorsSince counts over 1,000,000 made-up lines of 5 containers on
// one host, 1 in 1,000 of them an error, spread over 24 hours and over 7 days.
// It asks for the last 24 hours from a time just after a whole hour, so that
// almost a whole hour has to be read. It fails when an answer takes 1 second or
// more, or, with the records filled, when a count is not known.
func BenchmarkErrorsSince(b *testing.B) {
	const total = 1_000_000
	day := 24 * time.Hour
	for _, c := range []struct {
		name string
		span time.Duration
	}{{"24h", day}, {"7d", 7 * day}} {
		b.Run(c.name, func(b *testing.B) {
			s, _ := openTemp(b)
			fillSearch(b, s, total, c.span)
			if _, err := s.db.Exec(`UPDATE lines SET text = CAST(replace(CAST(text AS TEXT), 'level=info', 'level=error') AS BLOB) WHERE id % 1000 = 7`); err != nil {
				b.Fatal(err)
			}
			// Late in the hour after the last line, so that a day ago is in an
			// hour that has lines.
			now := t0.Add(c.span + 59*time.Minute)
			at(s, now)
			since := now.Add(-day).Truncate(time.Hour).Add(time.Second)
			ask := func() (took time.Duration, unknown int, errs int64) {
				began := time.Now()
				got, err := s.ErrorsSince(bg, "", since)
				took = time.Since(began)
				if err != nil || len(got) != 5 {
					b.Fatalf("%d containers, %v", len(got), err)
				}
				for _, g := range got {
					if !g.Known {
						unknown++
					}
					errs += g.Errors
				}
				if took >= time.Second {
					b.Fatalf("a request took %s", took)
				}
				return took, unknown, errs
			}
			first, firstUnknown, _ := ask()
			began := time.Now()
			count(b, s)
			filling := time.Since(began)
			var want int64
			for _, p := range plainCount(b, s, "", since) {
				want += p.Errors
			}
			if want == 0 {
				b.Fatal("no errors to count")
			}
			var slowest time.Duration
			b.ReportAllocs()
			for b.Loop() {
				took, unknown, errs := ask()
				if unknown != 0 || errs != want {
					b.Fatalf("%d unknown, %d errors, want %d", unknown, errs, want)
				}
				slowest = max(slowest, took)
			}
			b.ReportMetric(float64(slowest.Microseconds())/1000, "ms/slowest-request")
			b.ReportMetric(float64(filling.Microseconds())/1000, "ms/filling")
			b.ReportMetric(float64(first.Microseconds())/1000, "ms/first-unfilled")
			b.ReportMetric(float64(firstUnknown), "unknown-first")
		})
	}
}
