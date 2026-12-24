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

// appendAll stores the lines in batches and returns them with the ids that a
// new store gives them.
func appendAll(t testing.TB, s *Store, ls []logline.Line) []logline.Line {
	t.Helper()
	for i := 0; i < len(ls); i += 500 {
		if err := s.Append(ls[i:min(i+500, len(ls))]...); err != nil {
			t.Fatal(err)
		}
	}
	for i := range ls {
		ls[i].ID = int64(i + 1)
	}
	return ls
}

// searchAll pages through a search until there is no more. Each page that says
// there is more must give a cursor that is further back than the one before.
func searchAll(t testing.TB, s *Store, host, c, text string, start, end time.Time, n int, allowed time.Duration) (all []logline.Line, pages int) {
	t.Helper()
	var at Cursor
	for pages = 1; pages <= 20000; pages++ {
		got, next, more, err := s.search(bg, host, c, text, start, end, at, n, allowed)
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
		if next.ID < 1 || at.ID != 0 && !(next.TS < at.TS || next.TS == at.TS && next.ID < at.ID) {
			t.Fatalf("page %d: cursor %+v after %+v", pages, next, at)
		}
		at = next
	}
	t.Fatal("too many pages")
	return nil, 0
}

func TestSearchText(t *testing.T) {
	texts1 := []string{
		"upstream timeout",                  // 1
		"UPSTREAM TIMEOUT",                  // 2
		"100% sure",                         // 3
		"100 sure",                          // 4
		"a_b",                               // 5
		"axb",                               // 6
		`C:\temp`,                           // 7
		"C:temp",                            // 8
		"caf\u00c9",                         // 9
		"before\x00hidden needle",           // 10
		"bad \xff\xfe bytes then needle2",   // 11
		"",                                  // 12
		"@[`{ are beside the ASCII letters", // 13
	}
	s, _ := openTemp(t)
	var ls []logline.Line
	for i, text := range texts1 {
		ls = append(ls, ln("h", "web", t0.Add(time.Duration(i)), text))
	}
	appendAll(t, s, ls)
	for _, tc := range []struct {
		text string
		want []int64 // ids, newest first
	}{
		{"TIMEOUT", []int64{2, 1}},
		{"upstream timeout", []int64{2, 1}},
		{"Stream Time", []int64{2, 1}},
		{"%", []int64{3}},
		{"0% s", []int64{3}},
		{"_", []int64{5}},
		{"a_b", []int64{5}},
		{`\`, []int64{7}},
		{`:\T`, []int64{7}},
		{"caf\u00c9", []int64{9}},
		{"CAF\u00c9", []int64{9}},
		{"caf\u00e9", nil},
		{"hidden NEEDLE", []int64{10}},
		{"\x00hid", []int64{10}},
		{"needle2", []int64{11}},
		{"\xff\xfe", []int64{11}},
		{"@[`{", []int64{13}},
		{"`{ are", []int64{13}},
		{"nowhere", nil},
		{" ", []int64{13, 11, 10, 4, 3, 2, 1}},
	} {
		got, _, more, err := s.Search(bg, "", "", tc.text, time.Time{}, time.Time{}, Cursor{}, 100)
		if err != nil || more {
			t.Errorf("%q: more %v, %v", tc.text, more, err)
		}
		var ids []int64
		for _, l := range got {
			ids = append(ids, l.ID)
			if l.Text != texts1[l.ID-1] {
				t.Errorf("%q: line %d has text %q", tc.text, l.ID, l.Text)
			}
		}
		if !slices.Equal(ids, tc.want) {
			t.Errorf("%q: ids %v, want %v", tc.text, ids, tc.want)
		}
	}
	if _, _, _, err := s.Search(bg, "", "", "", time.Time{}, time.Time{}, Cursor{}, 100); err == nil {
		t.Error("an empty search: no error")
	}
	for _, n := range []int{0, -1} {
		if _, _, _, err := s.Search(bg, "", "", "a", time.Time{}, time.Time{}, Cursor{}, n); err == nil {
			t.Errorf("n=%d: no error", n)
		}
	}
}

func TestSearchWhere(t *testing.T) {
	s, _ := openTemp(t)
	var ls []logline.Line
	for i, p := range []struct{ host, c string }{
		{"a", "web"}, {"b", "web"}, {"a", "db"}, {"b", "cache"}, {"", "web"},
	} {
		ls = append(ls, logline.Line{
			Time: t0.Add(time.Duration(i) * time.Second), Host: p.host, Container: p.c, Stream: logstream.Stderr,
			Text: fmt.Sprint("needle \xff", i), ContainerID: fmt.Sprint("id", i), Image: "img:1",
			ComposeProject: "proj", ComposeService: "svc",
		}, ln(p.host, p.c, t0.Add(time.Duration(i)*time.Second), "hay"))
	}
	appendAll(t, s, ls)
	match := func(i int) logline.Line { return ls[2*i] }
	for _, tc := range []struct {
		host, c string
		want    []int // which pairs, newest first
	}{
		{"a", "web", []int{0}},
		{"", "web", []int{4, 1, 0}},
		{"a", "", []int{2, 0}},
		{"", "", []int{4, 3, 2, 1, 0}},
		{"", "nothere", nil},
		{"nothere", "", nil},
		{"b", "db", nil},
	} {
		got, _, more, err := s.Search(bg, tc.host, tc.c, "needle", time.Time{}, time.Time{}, Cursor{}, 100)
		if err != nil || more {
			t.Fatalf("%q %q: more %v, %v", tc.host, tc.c, more, err)
		}
		var want []logline.Line
		for _, i := range tc.want {
			want = append(want, match(i))
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q %q:\ngot  %+v\nwant %+v", tc.host, tc.c, got, want)
		}
	}
}

func TestSearchBounds(t *testing.T) {
	s, _ := openTemp(t)
	var ls []logline.Line
	for i := 0; i < 5; i++ {
		ls = append(ls, ln("a", "web", t0.Add(time.Duration(i)*time.Hour), fmt.Sprint("x", i)))
	}
	appendAll(t, s, ls)
	at := func(i int) Cursor { return Cursor{TS: ls[i].Time.UnixNano(), ID: ls[i].ID} }
	hour := func(i int) time.Time { return t0.Add(time.Duration(i) * time.Hour) }
	for _, tc := range []struct {
		name       string
		start, end time.Time
		before     Cursor
		want       []string
	}{
		{"start included, end excluded", hour(1), hour(3), Cursor{}, []string{"x2", "x1"}},
		{"no bounds", time.Time{}, time.Time{}, Cursor{}, []string{"x4", "x3", "x2", "x1", "x0"}},
		{"far bounds", time.Date(1500, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC), Cursor{}, []string{"x4", "x3", "x2", "x1", "x0"}},
		{"cursor in range", time.Time{}, time.Time{}, at(3), []string{"x2", "x1", "x0"}},
		{"cursor after end ignored", time.Time{}, hour(2), at(4), []string{"x1", "x0"}},
		{"cursor at end ignored", time.Time{}, hour(3), at(3), []string{"x2", "x1", "x0"}},
		{"cursor before start", hour(4), time.Time{}, at(3), nil},
		{"cursor at start", hour(3), time.Time{}, at(3), nil},
		{"start after end", hour(3), hour(1), Cursor{}, nil},
	} {
		got, _, more, err := s.Search(bg, "", "", "x", tc.start, tc.end, tc.before, 100)
		if err != nil || more || !slices.Equal(texts(got), tc.want) && len(got)+len(tc.want) > 0 {
			t.Errorf("%s: %v, more %v, %v; want %v", tc.name, texts(got), more, err, tc.want)
		}
	}
}

// plainFold is the test's own version of the comparison.
func plainFold(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func TestSearchMatchesPlainFilter(t *testing.T) {
	rng := rand.New(rand.NewPCG(77, 1))
	s, _ := openTemp(t)
	pairs := []struct {
		host, c string
		lines   int
	}{
		{"a", "web", 3500}, {"b", "web", 3200}, {"a", "db", 900}, {"b", "db", 40}, {"c", "cache", 3}, {"a", "api", 1200},
	}
	var ls []logline.Line
	for _, p := range pairs {
		for i := 0; i < p.lines; i++ {
			// 300 distinct times, so most lines share theirs with others, also
			// with lines of other containers.
			text := fmt.Sprint("line ", i)
			if rng.IntN(25) == 0 || p.lines < 100 && i%2 == 0 {
				text = []string{"Needle", "NEEDLE", "needle"}[rng.IntN(3)] + " " + text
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
		var want []logline.Line
		for _, l := range ls {
			if (w.host == "" || l.Host == w.host) && (w.c == "" || l.Container == w.c) &&
				(w.start.IsZero() || !l.Time.Before(w.start)) && (w.end.IsZero() || l.Time.Before(w.end)) &&
				strings.Contains(plainFold(l.Text), "needle") {
				want = append(want, l)
			}
		}
		slices.SortFunc(want, func(a, b logline.Line) int {
			if c := b.Time.Compare(a.Time); c != 0 {
				return c
			}
			return int(b.ID - a.ID)
		})
		if len(want) == 0 {
			t.Fatalf("%+v: nothing to find", w)
		}
		for _, n := range []int{1, 7, 1000} {
			for _, allowed := range []time.Duration{0, time.Hour} {
				got, pages := searchAll(t, s, w.host, w.c, "nEEdle", w.start, w.end, n, allowed)
				if !slices.Equal(got, want) {
					i := 0
					for i < len(got) && i < len(want) && got[i] == want[i] {
						i++
					}
					t.Errorf("%+v, n=%d, time %s: %d lines, want %d; first difference at %d (%d pages)", w, n, allowed, len(got), len(want), i, pages)
				}
			}
		}
	}
}

func TestSearchEndsEarly(t *testing.T) {
	s, _ := openTemp(t)
	var ls []logline.Line
	for i := 0; i < 5000; i++ {
		ls = append(ls, ln("h", []string{"web", "db"}[i%2], t0.Add(time.Duration(i)*time.Second), "hay"))
	}
	appendAll(t, s, ls)
	var at Cursor
	pages := 0
	for more := true; more; pages++ {
		if pages > 10 {
			t.Fatal("too many pages")
		}
		got, next, m, err := s.search(bg, "", "", "needle", time.Time{}, time.Time{}, at, 100, 0)
		if err != nil || len(got) != 0 {
			t.Fatalf("page %d: %d lines, %v", pages, len(got), err)
		}
		if m && (next.ID < 1 || at.ID != 0 && next.TS >= at.TS) {
			t.Fatalf("page %d: cursor %+v did not move back from %+v", pages, next, at)
		}
		at, more = next, m
	}
	// 2,500 lines in each of two containers, 1,000 a step.
	if pages != 3 {
		t.Errorf("%d pages, want 3", pages)
	}
	// With time to spare, one page reads them all.
	if _, _, more, err := s.Search(bg, "", "", "needle", time.Time{}, time.Time{}, Cursor{}, 100); err != nil || more {
		t.Errorf("Search: more %v, %v", more, err)
	}
}

func TestSearchLongLines(t *testing.T) {
	s, _ := openTemp(t)
	var ls []logline.Line
	for i := 0; i < 14; i++ {
		ls = append(ls, ln("h", []string{"web", "db"}[i%2], t0.Add(time.Duration(i)),
			fmt.Sprintf("%02d needle %s", i, strings.Repeat("x", 1<<20+100))))
	}
	appendAll(t, s, ls)
	for _, allowed := range []time.Duration{0, time.Hour} {
		var got []string
		var at Cursor
		pages, more := 0, true
		for ; more; pages++ {
			if pages > 30 {
				t.Fatal("too many pages")
			}
			page, next, m, err := s.search(bg, "", "", "NEEDLE", time.Time{}, time.Time{}, at, 100, allowed)
			if err != nil {
				t.Fatal(err)
			}
			size := 0
			for i, l := range page {
				if size >= PageBytes {
					t.Errorf("time %s: line %d of a page comes after %d bytes", allowed, i, size)
				}
				size += len(l.Text)
				got = append(got, l.Text[:2])
			}
			at, more = next, m
		}
		want := []string{"13", "12", "11", "10", "09", "08", "07", "06", "05", "04", "03", "02", "01", "00"}
		if !slices.Equal(got, want) {
			t.Errorf("time %s: %v", allowed, got)
		}
		if pages < 4 {
			t.Errorf("time %s: %d pages", allowed, pages)
		}
	}
}

func TestSearchWhileLinesArrive(t *testing.T) {
	s, _ := openTemp(t)
	sec := func(n int) time.Time { return t0.Add(time.Duration(n) * time.Second) }
	appendAll(t, s, []logline.Line{
		ln("h", "web", sec(0), "x o0"), ln("h", "db", sec(1), "x o1"), ln("h", "web", sec(2), "x o2"),
		ln("h", "db", sec(3), "x o3"), ln("h", "web", sec(4), "x o4"),
	})
	p1, at, more, err := s.Search(bg, "", "", "x", time.Time{}, time.Time{}, Cursor{}, 3)
	if err != nil || !more || !slices.Equal(texts(p1), []string{"x o4", "x o3", "x o2"}) {
		t.Fatalf("page 1 = %v, %v, %v", texts(p1), more, err)
	}
	if err := s.Append(
		ln("h", "web", sec(10), "x newer"),
		ln("h", "db", sec(2), "x same time"),
		ln("h", "db", t0.Add(500*time.Millisecond), "x late"),
	); err != nil {
		t.Fatal(err)
	}
	got := texts(p1)
	for i := 0; more; i++ {
		if i > 10 {
			t.Fatal("too many pages")
		}
		var page []logline.Line
		if page, at, more, err = s.Search(bg, "", "", "x", time.Time{}, time.Time{}, at, 3); err != nil {
			t.Fatal(err)
		}
		got = append(got, texts(page)...)
	}
	want := []string{"x o4", "x o3", "x o2", "x o1", "x late", "x o0"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// A line deleted between the step that found it and the read of its other
// columns is left out.
func TestSearchLeavesOutDeleted(t *testing.T) {
	s, _ := openTemp(t)
	appendAll(t, s, []logline.Line{ln("h", "web", t0, "gone"), ln("h", "web", t0.Add(time.Hour), "kept")})
	found := []rowLine{
		{id: 2, ts: t0.Add(time.Hour).UnixNano(), l: logline.Line{Text: "kept"}},
		{id: 1, ts: t0.UnixNano(), l: logline.Line{Text: "gone"}},
	}
	if _, err := s.DeleteBefore(bg, t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, err := s.searchLines(bg, found)
	if err != nil || !slices.Equal(texts(got), []string{"kept"}) || got[0].Host != "h" || got[0].ID != 2 {
		t.Errorf("got %+v, %v", got, err)
	}
}

// A page whose time is up reads one step, however many lines the store holds
// and however many share the cursor's time.
func TestSearchReadsFewPages(t *testing.T) {
	cost := func(n int) (first, second int) {
		s, _ := openTemp(t)
		fill(t, s, n, t0)
		read := func(at Cursor) (Cursor, int) {
			before := pagesRead(t, s)
			_, next, _, err := s.search(bg, "h0", "web", "nowhere", time.Time{}, time.Time{}, at, 10, 0)
			if err != nil {
				t.Fatal(err)
			}
			return next, pagesRead(t, s) - before
		}
		at, first := read(Cursor{})
		_, second = read(at)
		return
	}
	s1, s2 := cost(10000)
	l1, l2 := cost(100000)
	t.Logf("pages read, 10000 vs 100000 lines: first page %d vs %d, next page %d vs %d", s1, l1, s2, l2)
	if s1 == 0 || s2 == 0 || l1 >= 3*s1 || l2 >= 3*s2 {
		t.Errorf("pages read grow with the store: %d then %d, %d then %d", s1, l1, s2, l2)
	}
}

func TestSendDuringSearch(t *testing.T) {
	s, _ := openTemp(t)
	fill(t, s, 100000, t0)
	done := make(chan struct{})
	var found int
	var more bool
	var searchErr error
	go func() {
		defer close(done)
		var got []logline.Line
		got, _, more, searchErr = s.search(bg, "", "web", "nowhere", time.Time{}, time.Time{}, Cursor{}, 10, time.Hour)
		found = len(got)
	}()
	sent, during := 0, 0
	for finished := false; !finished; {
		select {
		case <-done:
			finished = true
		default:
		}
		if err := s.Send(ln("hs", "sent", t0.Add(2*time.Hour+time.Duration(sent)), "s")); err != nil {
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
	if searchErr != nil || found != 0 || more {
		t.Fatalf("search: %d lines, more %v, %v", found, more, searchErr)
	}
	t.Logf("sends finished during the search: %d", during)
	if during < 10 {
		t.Errorf("only %d sends finished during the search", during)
	}
	got, err := s.Last(bg, "hs", "sent", time.Time{}, sent+1)
	if err != nil || len(got) != sent {
		t.Errorf("stored %d of %d sent lines, %v", len(got), sent, err)
	}
}

func TestSearchCancelled(t *testing.T) {
	s, _ := openTemp(t)
	appendAll(t, s, []logline.Line{ln("h", "web", t0, "x")})
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, _, _, err := s.Search(ctx, "", "", "x", time.Time{}, time.Time{}, Cursor{}, 10); err == nil {
		t.Error("no error for a cancelled context")
	}
	if err := s.Send(ln("h", "web", t0.Add(time.Second), "y")); err != nil {
		t.Errorf("Send after a cancelled search: %v", err)
	}
}

func TestSearchLinePlan(t *testing.T) {
	s, _ := openTemp(t)
	var a, b, c int
	var plan string
	if err := s.db.QueryRow("EXPLAIN QUERY PLAN "+searchLineSQL, 1).Scan(&a, &b, &c, &plan); err != nil {
		t.Fatal(err)
	}
	if plan != "SEARCH lines USING INTEGER PRIMARY KEY (rowid=?)" {
		t.Errorf("plan = %s", plan)
	}
}

// fillSearch stores total made-up lines of about 120 bytes, spread evenly over
// span from t0, in turn for 5 containers on one host.
func fillSearch(t testing.TB, s *Store, total int, span time.Duration) {
	t.Helper()
	id := strings.Repeat("0123456789abcdef", 4)
	var batch []logline.Line
	for i := 0; i < total; i++ {
		c := fmt.Sprint("app-", i%5)
		word := "served"
		if i%10 == 3 {
			word = "Warning"
		}
		if i%10000 == 1234 {
			word = "OutOfMemory"
		}
		text := fmt.Sprintf("level=info msg=%q method=GET path=/api/items/%07d status=200 duration=%03dms request=%012x",
			"request "+word, i, i%997, i*2654435761)
		text += strings.Repeat(".", max(0, 120-len(text)))
		batch = append(batch, logline.Line{
			Time: t0.Add(time.Duration(i) * (span / time.Duration(total))), Host: "vps-1", Container: c, Stream: logstream.Stdout,
			Text: text, ContainerID: id, Image: "example/app:1.4", ComposeProject: "shop", ComposeService: c,
		})
		if len(batch) == 500 {
			if err := s.Append(batch...); err != nil {
				t.Fatal(err)
			}
			batch = batch[:0]
		}
	}
}

// BenchmarkSearch searches 1,000,000 made-up lines of 5 containers on one host,
// spread over 7 days. Each case reads page after page to the end; "nowhere" is
// in no line, "rare" in 1 of 10,000 and "common" in 1 of 10.
func BenchmarkSearch(b *testing.B) {
	const (
		total = 1_000_000
		limit = 500 // the API's default
		week  = 7 * 24 * time.Hour
	)
	s, _ := openTemp(b)
	fillSearch(b, s, total, week)
	end := t0.Add(week)
	search := func(b *testing.B, text string, over time.Duration, wantMatches int) {
		var slowest time.Duration
		var pages, matches int
		b.ReportAllocs()
		for b.Loop() {
			pages, matches = 0, 0
			var at Cursor
			for more := true; more; {
				began := time.Now()
				got, next, m, err := s.Search(bg, "", "", text, end.Add(-over), end, at, limit)
				if err != nil {
					b.Fatal(err)
				}
				slowest = max(slowest, time.Since(began))
				pages++
				matches += len(got)
				at, more = next, m
			}
		}
		if wantMatches >= 0 && matches != wantMatches {
			b.Fatalf("%d matches, want %d", matches, wantMatches)
		}
		b.ReportMetric(float64(slowest.Microseconds())/1000, "ms/slowest-page")
		b.ReportMetric(float64(pages), "pages")
		b.ReportMetric(float64(matches), "matches")
	}
	day := 24 * time.Hour
	for _, c := range []struct {
		name, text string
		over       time.Duration
		matches    int // -1: not checked
	}{
		{"24h/nowhere", "nosuchword", day, 0},
		{"24h/rare", "outofmemory", day, -1},
		{"24h/common", "warning", day, -1},
		{"7d/nowhere", "nosuchword", week, 0},
		{"7d/rare", "outofmemory", week, total / 10000},
		{"7d/common", "warning", week, total / 10},
		{"30d/nowhere", "nosuchword", 30 * day, 0},
	} {
		b.Run(c.name, func(b *testing.B) { search(b, c.text, c.over, c.matches) })
	}
}
