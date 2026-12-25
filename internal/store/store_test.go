package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
)

func openTemp(t testing.TB) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "t.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

var bg = context.Background()

func TestRoundTripFields(t *testing.T) {
	plus2 := time.FixedZone("x", 2*3600)
	t0 := time.Date(2001, 2, 3, 4, 5, 6, 7, time.UTC)
	full := logline.Line{
		Time: t0, Container: "web", Stream: logstream.Stdout, Text: "hello",
		Host: "vps1", ContainerID: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		Image: "myapp:1.4", ComposeProject: "proj", ComposeService: "svc",
	}
	with := func(f func(*logline.Line)) logline.Line { l := full; f(&l); return l }
	tests := []struct {
		name string
		l    logline.Line
	}{
		{"full", full},
		{"offset", with(func(l *logline.Line) { l.Time = time.Date(2001, 2, 3, 6, 5, 6, 7, plus2) })},
		{"stderr", with(func(l *logline.Line) { l.Stream = logstream.Stderr })},
		{"invalid utf8", with(func(l *logline.Line) { l.Text = "\xff\xfe raw" })},
		{"empty text", with(func(l *logline.Line) { l.Text = "" })},
		{"cr", with(func(l *logline.Line) { l.Text = "a\rb" })},
		{"unicode", with(func(l *logline.Line) { l.Text = "héllo — 日本" })},
		{"spaces", with(func(l *logline.Line) { l.Text = " two  spaces" })},
		{"empty attrs", logline.Line{Time: t0, Container: "web", Stream: logstream.Stdout, Text: "x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, _ := openTemp(t)
			if err := s.Append(tt.l); err != nil {
				t.Fatal(err)
			}
			got, err := s.Last(bg, "", "web", time.Time{}, 10)
			if err != nil || len(got) != 1 {
				t.Fatalf("Last = %v, %v", got, err)
			}
			g := got[0]
			if !g.Time.Equal(tt.l.Time) || g.Time.UnixNano() != tt.l.Time.UnixNano() {
				t.Errorf("time = %v, want %v", g.Time, tt.l.Time)
			}
			if g.ID != 1 {
				t.Errorf("id = %d, want 1", g.ID)
			}
			g.ID, g.Time, tt.l.Time = 0, time.Time{}, time.Time{}
			if g != tt.l {
				t.Errorf("line = %+v, want %+v", g, tt.l)
			}
		})
	}
}

func TestLastTenThousand(t *testing.T) {
	s, _ := openTemp(t)
	base := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	var all []logline.Line
	for i := 0; i < 10000; i++ {
		c := "web"
		if i%3 == 0 {
			c = "db"
		}
		all = append(all, logline.Line{
			Time:      base.Add(time.Duration(i/3) * time.Millisecond),
			Container: c, Stream: logstream.Stdout, Text: fmt.Sprintf("line %d", i),
		})
	}
	for i := 0; i < 50; i++ {
		if err := s.Send(all[i]); err != nil {
			t.Fatal(err)
		}
	}
	for i := 50; i < len(all); i += 500 {
		if err := s.Append(all[i:min(i+500, len(all))]...); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []string{"web", "db"} {
		var mine []logline.Line
		for _, l := range all {
			if l.Container == c {
				mine = append(mine, l)
			}
		}
		mid := mine[len(mine)/2].Time
		last := mine[len(mine)-1].Time
		for _, since := range []time.Time{{}, mid, mid.Add(1), last.Add(1)} {
			for _, n := range []int{1, 100, 20000} {
				var cand []logline.Line
				for _, l := range mine {
					if since.IsZero() || !l.Time.Before(since) {
						cand = append(cand, l)
					}
				}
				if len(cand) > n {
					cand = cand[len(cand)-n:]
				}
				got, err := s.Last(bg, "", c, since, n)
				if err != nil {
					t.Fatal(err)
				}
				if len(got) != len(cand) {
					t.Fatalf("%s since %v n %d: %d lines, want %d", c, since, n, len(got), len(cand))
				}
				for i := range got {
					if !got[i].Time.Equal(cand[i].Time) || got[i].Text != cand[i].Text || got[i].Container != c {
						t.Fatalf("%s since %v n %d: line %d = %+v, want %+v", c, since, n, i, got[i], cand[i])
					}
				}
			}
		}
	}
}

func TestLastHost(t *testing.T) {
	s, _ := openTemp(t)
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var all []logline.Line
	for i := 0; i < 6; i++ {
		h := "a"
		if i%2 == 1 {
			h = "b"
		}
		all = append(all, logline.Line{Time: base.Add(time.Duration(i) * time.Second), Container: "web", Stream: logstream.Stdout, Text: fmt.Sprint(i), Host: h})
	}
	if err := s.Append(all...); err != nil {
		t.Fatal(err)
	}
	texts := func(ls []logline.Line) (r []string) {
		for _, l := range ls {
			r = append(r, l.Host+":"+l.Text)
		}
		return
	}
	got, err := s.Last(bg, "a", "web", time.Time{}, 10)
	if err != nil || !reflect.DeepEqual(texts(got), []string{"a:0", "a:2", "a:4"}) {
		t.Errorf("host a = %v, %v", texts(got), err)
	}
	got, err = s.Last(bg, "", "web", time.Time{}, 10)
	if err != nil || !reflect.DeepEqual(texts(got), []string{"a:0", "b:1", "a:2", "b:3", "a:4", "b:5"}) {
		t.Errorf("any host = %v, %v", texts(got), err)
	}
	got, _ = s.Last(bg, "", "web", time.Time{}, 3)
	if !reflect.DeepEqual(texts(got), []string{"b:3", "a:4", "b:5"}) {
		t.Errorf("last 3 = %v", texts(got))
	}
}

func TestLastEqualTimestamps(t *testing.T) {
	s, _ := openTemp(t)
	ts := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 1; i <= 5; i++ {
		if err := s.Send(logline.Line{Time: ts, Container: "web", Stream: logstream.Stdout, Text: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.Last(bg, "", "web", time.Time{}, 3)
	if err != nil || len(got) != 3 || got[0].Text != "3" || got[1].Text != "4" || got[2].Text != "5" {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestLastUnknownContainer(t *testing.T) {
	s, _ := openTemp(t)
	s.Send(logline.Line{Time: time.Now(), Container: "web", Stream: logstream.Stdout, Text: "x"})
	for _, c := range []string{"nothere", "we", "WEB"} {
		got, err := s.Last(bg, "", c, time.Time{}, 10)
		if err != nil || len(got) != 0 {
			t.Errorf("%s: %v, %v", c, got, err)
		}
	}
}

func TestLastRejectsBadN(t *testing.T) {
	s, _ := openTemp(t)
	for _, n := range []int{0, -1} {
		if _, err := s.Last(bg, "", "web", time.Time{}, n); err == nil {
			t.Errorf("n=%d: no error", n)
		}
	}
}

func userVersion(t *testing.T, path string) int {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v int
	if err := db.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestReopen(t *testing.T) {
	s, path := openTemp(t)
	for i := 0; i < 5; i++ {
		s.Send(logline.Line{Time: time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC), Container: "web", Stream: logstream.Stderr, Text: fmt.Sprint(i)})
	}
	before, err := s.Last(bg, "", "web", time.Time{}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	after, err := s2.Last(bg, "", "web", time.Time{}, 3)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Errorf("after = %+v, %v; before %+v", after, err, before)
	}
	if v := userVersion(t, path); v != 2 {
		t.Errorf("user_version = %d", v)
	}
}

func TestOpenRefusesNewerSchema(t *testing.T) {
	s, path := openTemp(t)
	s.Close()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA user_version = 3"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := Open(path); err == nil || !contains(err.Error(), "3") {
		t.Errorf("err = %v", err)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestOpenCreatesPrivateFile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "new.db")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("new file: %v, %v", fi, err)
	}
	old := filepath.Join(dir, "old.db")
	if err := os.WriteFile(old, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(old, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err = Open(old)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if fi, _ := os.Stat(old); fi.Mode().Perm() != 0o644 {
		t.Errorf("existing file mode = %v", fi.Mode())
	}
}

func TestAppendRejects(t *testing.T) {
	s, _ := openTemp(t)
	ok := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mk := func(ts time.Time, st logstream.Stream) logline.Line {
		return logline.Line{Time: ts, Container: "web", Stream: st, Text: "x"}
	}
	bad := []logline.Line{
		mk(time.Date(1500, 1, 1, 0, 0, 0, 0, time.UTC), logstream.Stdout),
		mk(time.Date(2300, 1, 1, 0, 0, 0, 0, time.UTC), logstream.Stdout),
		mk(ok, 0),
		mk(ok, 3),
	}
	for i, l := range bad {
		if err := s.Append(l); err == nil {
			t.Errorf("bad %d: no error", i)
		}
	}
	if err := s.Append(mk(ok, logstream.Stdout), bad[0], mk(ok, logstream.Stdout)); err == nil {
		t.Error("batch: no error")
	}
	got, err := s.Last(bg, "", "web", time.Time{}, 10)
	if err != nil || len(got) != 0 {
		t.Errorf("stored %v, %v", got, err)
	}
}

func TestConcurrentSendAndRead(t *testing.T) {
	s, path := openTemp(t)
	r, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	stop := make(chan struct{})
	readErr := make(chan error, 1)
	go func() {
		defer close(readErr)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := r.Last(bg, "", "web", time.Time{}, 10); err != nil {
				readErr <- err
				return
			}
		}
	}()
	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 250; i++ {
				if err := s.Send(logline.Line{Time: time.Now(), Container: "web", Stream: logstream.Stdout, Text: "x"}); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(stop)
	if err := <-readErr; err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errs:
		t.Fatal(err)
	default:
	}
	got, err := r.Last(bg, "", "web", time.Time{}, 5000)
	if err != nil || len(got) != 1000 {
		t.Errorf("count = %d, %v", len(got), err)
	}
}

func TestSendAfterClose(t *testing.T) {
	s, _ := openTemp(t)
	s.Close()
	if err := s.Send(logline.Line{Time: time.Now(), Container: "web", Stream: logstream.Stdout}); err == nil {
		t.Error("no error")
	}
}

// ---- Containers and Between ----

func ln(host, c string, ts time.Time, text string) logline.Line {
	return logline.Line{Host: host, Container: c, Time: ts, Stream: logstream.Stdout, Text: text}
}

var t0 = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func texts(ls []logline.Line) []string {
	var o []string
	for _, l := range ls {
		o = append(o, l.Text)
	}
	return o
}

func TestContainers(t *testing.T) {
	s, _ := openTemp(t)
	got, err := s.Containers(bg, "")
	if err != nil || len(got) != 0 {
		t.Fatalf("empty = %v, %v", got, err)
	}
	var ls []logline.Line
	for i := 0; i < 3; i++ {
		for _, h := range []string{"b", "a"} {
			for _, c := range []string{"web", "db", "api"} {
				if c == "api" && h == "b" {
					continue
				}
				ls = append(ls, ln(h, c, t0.Add(time.Duration(len(ls))), "x"))
			}
		}
	}
	if err := s.Append(ls...); err != nil {
		t.Fatal(err)
	}
	want := []Container{{"a", "api"}, {"a", "db"}, {"b", "db"}, {"a", "web"}, {"b", "web"}}
	for i := 0; i < 2; i++ {
		got, err := s.Containers(bg, "")
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("Containers = %v, %v; want %v", got, err, want)
		}
	}
}

func TestContainersHost(t *testing.T) {
	s, _ := openTemp(t)
	s.Append(ln("a", "web", t0, "x"), ln("b", "web", t0, "x"), ln("a", "db", t0, "x"))
	got, _ := s.Containers(bg, "a")
	if want := []Container{{"a", "db"}, {"a", "web"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("a = %v", got)
	}
	got, _ = s.Containers(bg, "")
	if len(got) != 3 {
		t.Errorf("all = %v", got)
	}
	got, err := s.Containers(bg, "zzz")
	if err != nil || len(got) != 0 {
		t.Errorf("unknown = %v, %v", got, err)
	}
}

func pageAll(t *testing.T, s *Store, host, c string, start, end time.Time, n int) ([][]logline.Line, Cursor) {
	t.Helper()
	var pages [][]logline.Line
	var cur Cursor
	for i := 0; i < 100; i++ {
		got, next, err := s.Between(bg, host, c, start, end, cur, n)
		if err != nil {
			t.Fatal(err)
		}
		cur = next
		if len(got) == 0 {
			return pages, cur
		}
		pages = append(pages, got)
	}
	t.Fatal("too many pages")
	return nil, cur
}

func TestBetweenPages(t *testing.T) {
	for _, spread := range []bool{false, true} {
		s, _ := openTemp(t)
		var want, all []logline.Line
		for i := 0; i < 2500; i++ {
			h := "a"
			if spread && i%3 == 0 {
				h = "b"
			}
			l := ln(h, "web", t0.Add(time.Duration(i)*time.Second), fmt.Sprint(i))
			want = append(want, l)
			all = append(all, l, ln(h, "other", t0.Add(time.Duration(i)*time.Second), "o"))
		}
		if err := s.Append(all...); err != nil {
			t.Fatal(err)
		}
		host := "a"
		if spread {
			host = ""
		}
		pages, cur := pageAll(t, s, host, "web", time.Time{}, time.Time{}, 1000)
		if spread {
			pages, cur = pageAll(t, s, "", "web", time.Time{}, time.Time{}, 1000)
		}
		if !spread {
			// host a only: lines are all host a
			if len(pages) != 3 || len(pages[0]) != 1000 || len(pages[1]) != 1000 || len(pages[2]) != 500 {
				t.Fatalf("pages = %d", len(pages))
			}
		} else if len(pages) != 3 || len(pages[2]) != 500 {
			t.Fatalf("spread pages = %d", len(pages))
		}
		var joined []logline.Line
		for _, p := range pages {
			joined = append(joined, p...)
		}
		if len(joined) != 2500 {
			t.Fatalf("joined = %d", len(joined))
		}
		for i := range joined {
			if joined[i].Text != want[i].Text || joined[i].Host != want[i].Host {
				t.Fatalf("line %d = %+v, want %+v", i, joined[i], want[i])
			}
		}
		got, next, err := s.Between(bg, host, "web", time.Time{}, time.Time{}, cur, 1000)
		if err != nil || len(got) != 0 || next != cur {
			t.Fatalf("after end = %v, %v, %v", got, next, err)
		}
	}
}

func TestBetweenBounds(t *testing.T) {
	s, _ := openTemp(t)
	var ls []logline.Line
	for i := 0; i < 5; i++ {
		ls = append(ls, ln("a", "web", t0.Add(time.Duration(i)*time.Hour), fmt.Sprint(i)))
	}
	s.Append(ls...)
	get := func(start, end time.Time) []string {
		t.Helper()
		got, _, err := s.Between(bg, "", "web", start, end, Cursor{}, 100)
		if err != nil {
			t.Fatal(err)
		}
		return texts(got)
	}
	eq := func(name string, got []string, want ...string) {
		t.Helper()
		if len(got) == 0 && len(want) == 0 {
			return
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	eq("start incl end excl", get(t0.Add(1*time.Hour), t0.Add(3*time.Hour)), "1", "2")
	eq("zero start", get(time.Time{}, t0.Add(2*time.Hour)), "0", "1")
	eq("zero end", get(t0.Add(3*time.Hour), time.Time{}), "3", "4")
	eq("both zero", get(time.Time{}, time.Time{}), "0", "1", "2", "3", "4")
	eq("start==end", get(t0.Add(time.Hour), t0.Add(time.Hour)))
	eq("start>end", get(t0.Add(3*time.Hour), t0.Add(time.Hour)))
	eq("1500..2500", get(time.Date(1500, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC)), "0", "1", "2", "3", "4")
	eq("year 2500 start", get(time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC), time.Time{}))
	eq("year 1500 end", get(time.Time{}, time.Date(1500, 1, 1, 0, 0, 0, 0, time.UTC)))
	plus5 := time.FixedZone("p", 5*3600)
	eq("zone", get(t0.Add(2*time.Hour).In(plus5), time.Time{}), "2", "3", "4")
}

func TestBetweenEqualTimestamps(t *testing.T) {
	for _, host := range []string{"", "a"} {
		s, _ := openTemp(t)
		var ls []logline.Line
		for i := 0; i < 9; i++ {
			h := "a"
			if i%2 == 1 && host == "" {
				h = "b"
			}
			ls = append(ls, ln(h, "web", t0, fmt.Sprint(i)))
		}
		s.Append(ls...)
		pages, _ := pageAll(t, s, host, "web", time.Time{}, time.Time{}, 2)
		var got []string
		for _, p := range pages {
			got = append(got, texts(p)...)
		}
		want := []string{"0", "1", "2", "3", "4", "5", "6", "7", "8"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("host %q = %v", host, got)
		}
	}
}

func TestBetweenHost(t *testing.T) {
	s, _ := openTemp(t)
	s.Append(ln("a", "web", t0, "1"), ln("b", "web", t0.Add(1), "2"), ln("a", "web", t0.Add(2), "3"), ln("", "web", t0.Add(3), "4"))
	got, _, _ := s.Between(bg, "a", "web", time.Time{}, time.Time{}, Cursor{}, 10)
	if g := texts(got); !reflect.DeepEqual(g, []string{"1", "3"}) {
		t.Errorf("a = %v", g)
	}
	got, _, _ = s.Between(bg, "", "web", time.Time{}, time.Time{}, Cursor{}, 10)
	if g := texts(got); !reflect.DeepEqual(g, []string{"1", "2", "3", "4"}) {
		t.Errorf("all = %v", g)
	}
}

func TestBetweenFields(t *testing.T) {
	s, _ := openTemp(t)
	l := logline.Line{Time: t0.Add(5), Container: "web", Stream: logstream.Stderr, Text: "\xff\xfe raw",
		Host: "h", ContainerID: "cid", Image: "img:1", ComposeProject: "p", ComposeService: "svc"}
	s.Append(l)
	l.ID = 1
	got, cur, err := s.Between(bg, "", "web", time.Time{}, time.Time{}, Cursor{}, 5)
	if err != nil || len(got) != 1 || got[0] != l || !got[0].Time.Equal(l.Time) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if cur.TS != l.Time.UnixNano() || cur.ID == 0 {
		t.Errorf("cursor = %+v", cur)
	}
}

func TestBetweenRejectsBadN(t *testing.T) {
	s, _ := openTemp(t)
	for _, n := range []int{0, -1} {
		if _, _, err := s.Between(bg, "", "web", time.Time{}, time.Time{}, Cursor{}, n); err == nil {
			t.Errorf("n=%d: no error", n)
		}
	}
}

func TestBetweenUnknownContainer(t *testing.T) {
	s, _ := openTemp(t)
	s.Append(ln("a", "web", t0, "x"))
	for _, c := range []string{"nothere", "we", "WEB"} {
		got, _, err := s.Between(bg, "", c, time.Time{}, time.Time{}, Cursor{}, 5)
		if err != nil || len(got) != 0 {
			t.Errorf("%s = %v, %v", c, got, err)
		}
	}
}

func TestQueryPlans(t *testing.T) {
	s, _ := openTemp(t)
	cases := []struct {
		name, sql string
		args      []any
		must      []string
	}{
		{"containerFirst", containerFirstSQL, []any{""}, []string{"(container>?)"}},
		{"containerNext", containerNextSQL, []any{""}, []string{"(container>?)"}},
		{"hostFirst", hostFirstSQL, []any{"", ""}, []string{"(container=? AND host>?)"}},
		{"hostNext", hostNextSQL, []any{"", ""}, []string{"(container=? AND host>?)"}},
		{"betweenTie", betweenTieSQL, []any{"c", "h", int64(0), int64(0), int64(5), 10}, []string{"container=?", "host=?", "ts=?", "id>?"}},
		{"betweenRange", betweenRangeSQL, []any{"c", "h", int64(0), int64(5), 10}, []string{"container=?", "host=?", "ts>?", "ts<?"}},
		{"newestTie", newestTieSQL, []any{"c", "h", int64(5), int64(10), int64(0), 10}, []string{"container=?", "host=?", "ts=?", "id<?"}},
		{"newestRange", newestRangeSQL, []any{"c", "h", int64(0), int64(5), 10}, []string{"container=?", "host=?", "ts>?", "ts<?"}},
		{"searchTie", searchTieSQL, []any{"c", "h", int64(5), int64(10), int64(0), 10}, []string{"container=?", "host=?", "ts=?", "id<?"}},
		{"searchRange", searchRangeSQL, []any{"c", "h", int64(0), int64(5), 10}, []string{"container=?", "host=?", "ts>?", "ts<?"}},
		{"searchOldestTie", searchOldestTieSQL, []any{"c", "h", int64(5), int64(10), int64(99), 10}, []string{"container=?", "host=?", "ts=?", "id>?"}},
		{"searchOldestRange", searchOldestRangeSQL, []any{"c", "h", int64(0), int64(5), 10}, []string{"container=?", "host=?", "ts>?", "ts<?"}},
		{"insertRepeat", insertSQL, []any{"h", "c", int64(5), 1, []byte("x"), "id", "", "", "", 1, 1}, []string{"container=?", "host=?", "ts=?"}},
		{"latest", latestSQL, []any{"c", "h"}, []string{"container=? AND host=?"}},
		{"delete", deleteSQL, []any{"c", "h", int64(5), 10}, []string{"container=?", "host=?", "ts<?", "SEARCH lines USING INTEGER PRIMARY KEY"}},
	}
	for _, c := range cases {
		rows, err := s.db.QueryContext(bg, "EXPLAIN QUERY PLAN "+c.sql, c.args...)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		var plan string
		for rows.Next() {
			var a, b, d int
			var detail string
			if err := rows.Scan(&a, &b, &d, &detail); err != nil {
				t.Fatal(err)
			}
			plan += detail + "\n"
		}
		rows.Close()
		t.Logf("%s: %s", c.name, plan)
		// The insert reads its one constant row of values; that is no table scan.
		if !strings.Contains(plan, "SEARCH") || !strings.Contains(plan, "lines_container_host_ts") ||
			strings.Contains(strings.ReplaceAll(plan, "SCAN CONSTANT ROW", ""), "SCAN") || strings.Contains(plan, "TEMP B-TREE") || strings.Contains(plan, "(container,host)") {
			t.Errorf("%s plan bad: %s", c.name, plan)
		}
		for _, m := range c.must {
			if !strings.Contains(plan, m) {
				t.Errorf("%s plan lacks %q: %s", c.name, m, plan)
			}
		}
	}
}

// ---- BetweenNewest ----

func pageAllNewest(t *testing.T, s *Store, host, c string, start, end time.Time, n int) ([][]logline.Line, Cursor) {
	t.Helper()
	var pages [][]logline.Line
	var cur Cursor
	for i := 0; i < 100; i++ {
		got, next, err := s.BetweenNewest(bg, host, c, start, end, cur, n)
		if err != nil {
			t.Fatal(err)
		}
		cur = next
		if len(got) == 0 {
			return pages, cur
		}
		pages = append(pages, got)
	}
	t.Fatal("too many pages")
	return nil, cur
}

func TestBetweenNewestPages(t *testing.T) {
	for _, spread := range []bool{false, true} {
		s, _ := openTemp(t)
		var want, all []logline.Line
		for i := 0; i < 2500; i++ {
			h := "a"
			if spread && i%3 == 0 {
				h = "b"
			}
			l := ln(h, "web", t0.Add(time.Duration(i)*time.Second), fmt.Sprint(i))
			want = append(want, l)
			all = append(all, l, ln(h, "other", t0.Add(time.Duration(i)*time.Second), "o"))
		}
		if err := s.Append(all...); err != nil {
			t.Fatal(err)
		}
		host := "a"
		if spread {
			host = ""
		}
		pages, cur := pageAllNewest(t, s, host, "web", time.Time{}, time.Time{}, 1000)
		if len(pages) != 3 || len(pages[0]) != 1000 || len(pages[1]) != 1000 || len(pages[2]) != 500 {
			t.Fatalf("spread=%v: %d pages", spread, len(pages))
		}
		var joined []logline.Line
		for _, p := range pages {
			joined = append(joined, p...)
		}
		if len(joined) != 2500 {
			t.Fatalf("joined = %d", len(joined))
		}
		for i := range joined {
			w := want[len(want)-1-i]
			if joined[i].Text != w.Text || joined[i].Host != w.Host {
				t.Fatalf("line %d = %+v, want %+v", i, joined[i], w)
			}
		}
		got, next, err := s.BetweenNewest(bg, host, "web", time.Time{}, time.Time{}, cur, 1000)
		if err != nil || len(got) != 0 || next != cur {
			t.Fatalf("after end = %v, %v, %v", got, next, err)
		}
	}
}

func TestBetweenNewestEqualTimestamps(t *testing.T) {
	for _, host := range []string{"", "a"} {
		s, _ := openTemp(t)
		var ls []logline.Line
		for i := 0; i < 9; i++ {
			h := "a"
			if i%2 == 1 && host == "" {
				h = "b"
			}
			ls = append(ls, ln(h, "web", t0, fmt.Sprint(i)))
		}
		s.Append(ls...)
		pages, _ := pageAllNewest(t, s, host, "web", time.Time{}, time.Time{}, 2)
		var got []string
		for _, p := range pages {
			got = append(got, texts(p)...)
		}
		want := []string{"8", "7", "6", "5", "4", "3", "2", "1", "0"}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("host %q = %v", host, got)
		}
	}
}

func TestBetweenNewestBounds(t *testing.T) {
	s, _ := openTemp(t)
	var ls []logline.Line
	for i := 0; i < 5; i++ {
		ls = append(ls, ln("a", "web", t0.Add(time.Duration(i)*time.Hour), fmt.Sprint(i)))
	}
	s.Append(ls...)
	get := func(start, end time.Time, cur Cursor) []string {
		t.Helper()
		got, _, err := s.BetweenNewest(bg, "", "web", start, end, cur, 100)
		if err != nil {
			t.Fatal(err)
		}
		return texts(got)
	}
	eq := func(name string, got []string, want ...string) {
		t.Helper()
		if len(got) == 0 && len(want) == 0 {
			return
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	z := Cursor{}
	eq("start incl end excl", get(t0.Add(1*time.Hour), t0.Add(3*time.Hour), z), "2", "1")
	eq("zero start", get(time.Time{}, t0.Add(2*time.Hour), z), "1", "0")
	eq("zero end", get(t0.Add(3*time.Hour), time.Time{}, z), "4", "3")
	eq("both zero", get(time.Time{}, time.Time{}, z), "4", "3", "2", "1", "0")
	eq("start==end", get(t0.Add(time.Hour), t0.Add(time.Hour), z))
	eq("start>end", get(t0.Add(3*time.Hour), t0.Add(time.Hour), z))
	eq("1500..2500", get(time.Date(1500, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC), z), "4", "3", "2", "1", "0")
	eq("year 2500 start", get(time.Date(2500, 1, 1, 0, 0, 0, 0, time.UTC), time.Time{}, z))
	eq("year 1500 end", get(time.Time{}, time.Date(1500, 1, 1, 0, 0, 0, 0, time.UTC), z))
	plus5 := time.FixedZone("p", 5*3600)
	eq("zone", get(t0.Add(2*time.Hour).In(plus5), time.Time{}, z), "4", "3", "2")
	// Cursors: take the cursor of line 3 (the last of a page of 2 from the end).
	_, cur3, _ := s.BetweenNewest(bg, "", "web", time.Time{}, time.Time{}, z, 2)
	eq("cursor in range", get(time.Time{}, time.Time{}, cur3), "2", "1", "0")
	eq("cursor at or after end ignored", get(time.Time{}, t0.Add(3*time.Hour), cur3), "2", "1", "0")
	// A cursor strictly after end: line 4 is at t0+4h, end is t0+2h. Using the
	// cursor would return 3 and 2, which are at or after end.
	_, cur4, _ := s.BetweenNewest(bg, "", "web", time.Time{}, time.Time{}, z, 1)
	eq("cursor strictly after end ignored", get(time.Time{}, t0.Add(2*time.Hour), cur4), "1", "0")
	eq("cursor before start", get(t0.Add(4*time.Hour), time.Time{}, cur3))
}

func TestBetweenNewestHost(t *testing.T) {
	s, _ := openTemp(t)
	s.Append(ln("a", "web", t0, "1"), ln("b", "web", t0.Add(1), "2"), ln("a", "web", t0.Add(2), "3"), ln("", "web", t0.Add(3), "4"))
	got, _, _ := s.BetweenNewest(bg, "a", "web", time.Time{}, time.Time{}, Cursor{}, 10)
	if g := texts(got); !reflect.DeepEqual(g, []string{"3", "1"}) {
		t.Errorf("a = %v", g)
	}
	got, _, _ = s.BetweenNewest(bg, "", "web", time.Time{}, time.Time{}, Cursor{}, 10)
	if g := texts(got); !reflect.DeepEqual(g, []string{"4", "3", "2", "1"}) {
		t.Errorf("all = %v", g)
	}
}

func TestBetweenNewestLineAddedBetweenPages(t *testing.T) {
	s, _ := openTemp(t)
	tie := t0.Add(2 * time.Second)
	if err := s.Append(
		ln("a", "web", t0, "o0"),
		ln("b", "web", t0.Add(time.Second), "o1"),
		ln("a", "web", tie, "o2"),
		ln("b", "web", tie, "o3"),
		ln("a", "web", tie, "o4"),
		ln("b", "web", t0.Add(3*time.Second), "o5"),
	); err != nil {
		t.Fatal(err)
	}
	p1, cur, err := s.BetweenNewest(bg, "", "web", time.Time{}, time.Time{}, Cursor{}, 3)
	if err != nil {
		t.Fatal(err)
	}
	if g := texts(p1); !reflect.DeepEqual(g, []string{"o5", "o4", "o3"}) {
		t.Fatalf("page 1 = %v", g)
	}
	// Stored in plain sequence, between the two reads.
	if err := s.Append(
		ln("a", "web", t0.Add(10*time.Second), "new"),
		ln("a", "web", tie, "sameTS"),
		ln("b", "web", t0.Add(500*time.Millisecond), "late"),
	); err != nil {
		t.Fatal(err)
	}
	var got []string
	got = append(got, texts(p1)...)
	for i := 0; i < 20; i++ {
		ls, next, err := s.BetweenNewest(bg, "", "web", time.Time{}, time.Time{}, cur, 3)
		if err != nil {
			t.Fatal(err)
		}
		if len(ls) == 0 {
			break
		}
		got = append(got, texts(ls)...)
		cur = next
	}
	want := []string{"o5", "o4", "o3", "o2", "o1", "late", "o0"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestBetweenNewestRejectsBadN(t *testing.T) {
	s, _ := openTemp(t)
	for _, n := range []int{0, -1} {
		if _, _, err := s.BetweenNewest(bg, "", "web", time.Time{}, time.Time{}, Cursor{}, n); err == nil {
			t.Errorf("n=%d: no error", n)
		}
	}
}

func TestBetweenNewestUnknownContainer(t *testing.T) {
	s, _ := openTemp(t)
	s.Append(ln("a", "web", t0, "x"))
	for _, c := range []string{"nothere", "we", "WEB"} {
		got, _, err := s.BetweenNewest(bg, "", c, time.Time{}, time.Time{}, Cursor{}, 5)
		if err != nil || len(got) != 0 {
			t.Errorf("%s = %v, %v", c, got, err)
		}
	}
}

func TestBetweenNewestReadsFewPages(t *testing.T) {
	read := func(s *Store, cur Cursor) (Cursor, int) {
		before := pagesRead(t, s)
		_, next, err := s.BetweenNewest(bg, "", "web", time.Time{}, time.Time{}, cur, 10)
		if err != nil {
			t.Fatal(err)
		}
		return next, pagesRead(t, s) - before
	}
	cost := func(n int) (a, b, c int) {
		s, _ := openTemp(t)
		fill(t, s, n, t0)
		cur, a := read(s, Cursor{})
		_, b = read(s, cur)
		s2, _ := openTemp(t)
		for i := 0; i < n; i += 500 {
			var batch []logline.Line
			for j := i; j < min(i+500, n); j++ {
				batch = append(batch, ln(fmt.Sprint("h", j%2), "web", t0.Add(time.Duration(j)*time.Second), "x"))
			}
			if err := s2.Append(batch...); err != nil {
				t.Fatal(err)
			}
		}
		_, c = read(s2, Cursor{})
		return
	}
	sa, sb, sc := cost(2000)
	la, lb, lc := cost(100000)
	t.Logf("pages read, 2000 vs 100000 lines: first page tie %d vs %d, mid-tie page %d vs %d, distinct first page %d vs %d", sa, la, sb, lb, sc, lc)
	for name, p := range map[string][2]int{"first page (one ts)": {sa, la}, "mid-tie page": {sb, lb}, "first page (distinct)": {sc, lc}} {
		if p[0] == 0 || p[1] >= 3*p[0] {
			t.Errorf("%s: pages read grow with the table: %d then %d", name, p[0], p[1])
		}
	}
}

// ---- DeleteBefore ----

func TestDeleteBefore(t *testing.T) {
	s, _ := openTemp(t)
	cut := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	if n, err := s.DeleteBefore(bg, cut); err != nil || n != 0 {
		t.Fatalf("empty store = %d, %v", n, err)
	}
	var all, want []logline.Line
	add := func(l logline.Line, keep bool) {
		all = append(all, l)
		if keep {
			want = append(want, l)
		}
	}
	// a pair with more than one batch of old lines, and one new line
	for i := 0; i < 2*deleteBatch+37; i++ {
		add(ln("h1", "big", cut.Add(-time.Duration(i+2)*time.Second), fmt.Sprintf("old%d", i)), false)
	}
	add(ln("h1", "big", cut.Add(time.Second), "bignew"), true)
	// edges: 1 ns before, exactly at, 1 ns after
	add(ln("h1", "edge", cut.Add(-time.Nanosecond), "before"), false)
	add(ln("h1", "edge", cut, "at"), true)
	add(ln("h1", "edge", cut.Add(time.Nanosecond), "after"), true)
	// only old, only new, empty container, empty host, other host
	add(ln("h1", "oldonly", cut.Add(-time.Hour), "o1"), false)
	add(ln("h2", "oldonly", cut.Add(-time.Hour), "o2"), false)
	add(ln("h1", "newonly", cut.Add(time.Hour), "n1"), true)
	add(ln("h1", "", cut.Add(-time.Hour), "emptyc-old"), false)
	add(ln("h1", "", cut.Add(time.Hour), "emptyc-new"), true)
	add(ln("", "web", cut.Add(-time.Hour), "emptyh-old"), false)
	add(ln("", "web", cut.Add(time.Hour), "emptyh-new"), true)
	add(ln("h2", "web", cut.Add(-time.Hour), "otherh-old"), false)
	add(ln("h2", "web", cut.Add(time.Hour), "otherh-new"), true)
	for i := 0; i < len(all); i += 500 {
		if err := s.Append(all[i:min(i+500, len(all))]...); err != nil {
			t.Fatal(err)
		}
	}
	wantN := int64(len(all) - len(want))
	n, err := s.DeleteBefore(bg, cut)
	if err != nil || n != wantN {
		t.Fatalf("deleted %d, %v; want %d", n, err, wantN)
	}
	var left []string
	pairs, err := s.Containers(bg, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range pairs {
		got, err := s.Last(bg, p.Host, p.Name, time.Time{}, 100000)
		if err != nil {
			t.Fatal(err)
		}
		if p.Host == "" {
			// Last treats an empty host as every host; keep only this pair's lines
			var only []logline.Line
			for _, l := range got {
				if l.Host == "" {
					only = append(only, l)
				}
			}
			got = only
		}
		left = append(left, texts(got)...)
	}
	var wantTexts []string
	for _, l := range want {
		wantTexts = append(wantTexts, l.Text)
	}
	sort.Strings(left)
	sort.Strings(wantTexts)
	if !reflect.DeepEqual(left, wantTexts) {
		t.Errorf("left = %v\nwant %v", left, wantTexts)
	}
	if n, err := s.DeleteBefore(bg, cut); err != nil || n != 0 {
		t.Errorf("second run = %d, %v", n, err)
	}
	for _, bad := range []time.Time{minTime.Add(-time.Nanosecond), maxTime, maxTime.Add(time.Hour)} {
		if _, err := s.DeleteBefore(bg, bad); err == nil {
			t.Errorf("cutoff %s: no error", bad)
		}
	}
}

func TestDeleteBeforeCancelled(t *testing.T) {
	s, _ := openTemp(t)
	s.Append(ln("h", "web", t0, "x"))
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := s.DeleteBefore(ctx, t0.Add(time.Hour)); err == nil {
		t.Error("no error for a cancelled context")
	}
	if err := s.Send(ln("h", "web", t0.Add(time.Second), "y")); err != nil {
		t.Errorf("Send after cancelled delete: %v", err)
	}
}

// oldSchema is a literal copy of the schema of today's files.
const oldSchema = `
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

func TestDeleteBeforeExistingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(oldSchema); err != nil {
		t.Fatal(err)
	}
	cut := t0
	for i, ts := range []time.Time{cut.Add(-time.Hour), cut.Add(time.Hour)} {
		if _, err := db.Exec(insertSQL, "h", "web", ts.UnixNano(), int(logstream.Stdout), []byte(fmt.Sprint("l", i)), "", "", "", "", 0, 1); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	n, err := s.DeleteBefore(bg, cut)
	if err != nil || n != 1 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	got, err := s.Last(bg, "h", "web", time.Time{}, 10)
	if err != nil || !reflect.DeepEqual(texts(got), []string{"l1"}) {
		t.Errorf("left = %v, %v", texts(got), err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if v := userVersion(t, path); v != 2 {
		t.Errorf("user_version = %d", v)
	}
}

// pagesRead returns the page-cache hits plus misses of the store's connection so far.
func pagesRead(t *testing.T, s *Store) int {
	t.Helper()
	c, err := s.db.Conn(bg)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	total := 0
	err = c.Raw(func(dc any) error {
		for _, op := range []sqlite.DBStatusOp{sqlite.DBStatusCacheHit, sqlite.DBStatusCacheMiss} {
			cur, _, err := dc.(sqlite.DBStatus).Status(op, false)
			if err != nil {
				return err
			}
			total += cur
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return total
}

// fill stores n lines in two pairs, all at ts, in batches of 500.
func fill(t *testing.T, s *Store, n int, ts time.Time) {
	t.Helper()
	for i := 0; i < n; i += 500 {
		var b []logline.Line
		for j := i; j < min(i+500, n); j++ {
			b = append(b, ln(fmt.Sprint("h", j%2), "web", ts, "x"))
		}
		if err := s.Append(b...); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDeleteReadsFewPages(t *testing.T) {
	cost := func(n int) int {
		s, _ := openTemp(t)
		fill(t, s, n, t0.Add(time.Hour))
		before := pagesRead(t, s)
		if d, err := s.DeleteBefore(bg, t0); err != nil || d != 0 {
			t.Fatalf("deleted %d, %v", d, err)
		}
		return pagesRead(t, s) - before
	}
	small, large := cost(2000), cost(100000)
	t.Logf("pages read: 2000 lines = %d, 100000 lines = %d", small, large)
	if small == 0 || large >= 3*small {
		t.Errorf("pages read grow with the table: %d then %d", small, large)
	}
}

func TestSendDuringLargeDelete(t *testing.T) {
	s, path := openTemp(t)
	fill(t, s, 100000, t0)
	done := make(chan struct{})
	var delN int64
	var delErr error
	go func() {
		defer close(done)
		delN, delErr = s.DeleteBefore(bg, t0.Add(time.Hour))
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
	if delErr != nil || delN != 100000 {
		t.Fatalf("deleted %d, %v", delN, delErr)
	}
	t.Logf("sends finished during the delete: %d", during)
	if during < 10 {
		t.Errorf("only %d sends finished during the delete", during)
	}
	got, err := s.Last(bg, "hs", "sent", time.Time{}, sent+1)
	if err != nil || len(got) != sent {
		t.Errorf("stored %d of %d sent lines, %v", len(got), sent, err)
	}
	if rest, err := s.Last(bg, "", "web", time.Time{}, 10); err != nil || len(rest) != 0 {
		t.Errorf("old lines left: %d, %v", len(rest), err)
	}
	fi, err := os.Stat(path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("-wal size: %d bytes", fi.Size())
	if fi.Size() >= 16<<20 {
		t.Errorf("-wal is %d bytes", fi.Size())
	}
}

func TestFileSizeLevelsOff(t *testing.T) {
	s, path := openTemp(t)
	id := strings.Repeat("c", 64)
	text := strings.Repeat("t", 200)
	for round := 0; round < 8; round++ {
		base := t0.Add(time.Duration(round) * time.Hour)
		for i := 0; i < 20000; i += 500 {
			var b []logline.Line
			for j := i; j < i+500; j++ {
				l := ln("h", "web", base.Add(time.Duration(j)*time.Millisecond), text)
				l.ContainerID = id
				b = append(b, l)
			}
			if err := s.Append(b...); err != nil {
				t.Fatal(err)
			}
		}
		if n, err := s.DeleteBefore(bg, base.Add(time.Hour)); err != nil || n != 20000 {
			t.Fatalf("round %d: deleted %d, %v", round, n, err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("file size: %d bytes", fi.Size())
	if fi.Size() >= 12<<20 {
		t.Errorf("file is %d bytes", fi.Size())
	}
}

// ---- Repeats (ADR 0035) ----

func rl(occ uint32, mut func(*logline.Line)) logline.Line {
	l := logline.Line{
		Time: t0, Host: "vps", Container: "web", ContainerID: "id1", Stream: logstream.Stdout,
		Text: "same", Occurrence: occ,
	}
	if mut != nil {
		mut(&l)
	}
	return l
}

func countAll(t *testing.T, s *Store) int {
	t.Helper()
	got, err := s.Last(bg, "", "web", time.Time{}, 1000000)
	if err != nil {
		t.Fatal(err)
	}
	return len(got)
}

func TestRepeatSkipped(t *testing.T) {
	s, _ := openTemp(t)
	for i := 0; i < 3; i++ {
		if err := s.Append(rl(1, nil)); err != nil {
			t.Fatal(err)
		}
	}
	if n := countAll(t, s); n != 1 {
		t.Errorf("stored %d lines, want 1", n)
	}
}

func TestRepeatTwinsKept(t *testing.T) {
	s, _ := openTemp(t)
	// Twins in one Append, then the same two sent again, then both in separate Appends.
	if err := s.Append(rl(1, nil), rl(2, nil)); err != nil {
		t.Fatal(err)
	}
	if n := countAll(t, s); n != 2 {
		t.Fatalf("after first append: %d lines, want 2", n)
	}
	if err := s.Append(rl(1, nil), rl(2, nil)); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(rl(1, nil)); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(rl(2, nil)); err != nil {
		t.Fatal(err)
	}
	if n := countAll(t, s); n != 2 {
		t.Errorf("after resends: %d lines, want 2", n)
	}
	// A third twin is new.
	if err := s.Append(rl(3, nil)); err != nil {
		t.Fatal(err)
	}
	if n := countAll(t, s); n != 3 {
		t.Errorf("after third twin: %d lines, want 3", n)
	}
}

func TestRepeatUnknownOccurrence(t *testing.T) {
	s, _ := openTemp(t)
	for i := 0; i < 3; i++ {
		if err := s.Append(rl(0, nil)); err != nil {
			t.Fatal(err)
		}
	}
	if n := countAll(t, s); n != 3 {
		t.Errorf("stored %d lines, want 3", n)
	}
	// Lines stored without an occurrence count as already stored for a new agent.
	if err := s.Append(rl(1, nil), rl(2, nil), rl(3, nil)); err != nil {
		t.Fatal(err)
	}
	if n := countAll(t, s); n != 3 {
		t.Errorf("after occurrences 1..3: %d lines, want 3", n)
	}
}

func TestRepeatOtherContainerID(t *testing.T) {
	s, _ := openTemp(t)
	if err := s.Append(rl(1, nil)); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(rl(1, func(l *logline.Line) { l.ContainerID = "id2" })); err != nil {
		t.Fatal(err)
	}
	if n := countAll(t, s); n != 2 {
		t.Errorf("stored %d lines, want 2", n)
	}
}

func TestRepeatDiffers(t *testing.T) {
	s, _ := openTemp(t)
	base := rl(1, nil)
	if err := s.Append(base); err != nil {
		t.Fatal(err)
	}
	variants := []func(*logline.Line){
		func(l *logline.Line) { l.Stream = logstream.Stderr },
		func(l *logline.Line) { l.Host = "other" },
		func(l *logline.Line) { l.Time = t0.Add(time.Nanosecond) },
		func(l *logline.Line) { l.Text = "same!" },
		func(l *logline.Line) { l.Text = "" },
		func(l *logline.Line) { l.Text = "\xff\xfe" },
	}
	for _, v := range variants {
		if err := s.Append(rl(1, v)); err != nil {
			t.Fatal(err)
		}
	}
	want := 1 + len(variants)
	if n := countAll(t, s); n != want {
		t.Fatalf("stored %d lines, want %d", n, want)
	}
	// Sending every one again stores nothing, including empty and invalid UTF-8 text.
	if err := s.Append(base); err != nil {
		t.Fatal(err)
	}
	for _, v := range variants {
		if err := s.Append(rl(1, v)); err != nil {
			t.Fatal(err)
		}
	}
	if n := countAll(t, s); n != want {
		t.Errorf("after resend: %d lines, want %d", n, want)
	}
}

func TestAppendRefusedError(t *testing.T) {
	s, _ := openTemp(t)
	bad := []logline.Line{
		{Time: time.Date(1500, 1, 1, 0, 0, 0, 0, time.UTC), Container: "web", Stream: logstream.Stdout},
		{Time: t0, Container: "web", Stream: 9},
	}
	for _, l := range bad {
		if err := s.Append(l); !errors.Is(err, logline.ErrRefused) {
			t.Errorf("err = %v, want ErrRefused", err)
		}
	}
}

// repeatCost returns the pages read while the store skips 500 repeats, in a
// store of n lines that all have different timestamps.
func repeatCost(t *testing.T, n int) int {
	s, _ := openTemp(t)
	for i := 0; i < n; i += 500 {
		var b []logline.Line
		for j := i; j < min(i+500, n); j++ {
			l := rl(1, nil)
			l.Time = t0.Add(time.Duration(j) * time.Second)
			b = append(b, l)
		}
		if err := s.Append(b...); err != nil {
			t.Fatal(err)
		}
	}
	var again []logline.Line
	for j := n - 500; j < n; j++ {
		l := rl(1, nil)
		l.Time = t0.Add(time.Duration(j) * time.Second)
		again = append(again, l)
	}
	before := pagesRead(t, s)
	if err := s.Append(again...); err != nil {
		t.Fatal(err)
	}
	cost := pagesRead(t, s) - before
	if got := countAll(t, s); got != n {
		t.Fatalf("stored %d lines, want %d", got, n)
	}
	return cost
}

func TestRepeatReadsFewPages(t *testing.T) {
	small, large := repeatCost(t, 2000), repeatCost(t, 100000)
	t.Logf("pages read: 2000 lines = %d, 100000 lines = %d", small, large)
	if small <= 0 || large >= 3*small {
		t.Errorf("pages read grow with the store: %d then %d", small, large)
	}
}

// ---- Latest ----

func lnID(host, c, id string, ts time.Time, text string) logline.Line {
	l := ln(host, c, ts, text)
	l.ContainerID = id
	return l
}

func TestLatest(t *testing.T) {
	exact := t0.Add(1234567891 * time.Nanosecond)
	type want struct {
		ok bool
		ts time.Time
	}
	cases := []struct {
		name  string
		lines []logline.Line
		host  string
		id    string
		want  want
	}{
		{"empty store", nil, "h", "id1", want{}},
		{"newest has the ID", []logline.Line{lnID("h", "web", "id1", t0, "a"), lnID("h", "web", "id1", exact, "b")}, "h", "id1", want{true, exact}},
		{"newest has another ID", []logline.Line{lnID("h", "web", "id1", t0, "a"), lnID("h", "web", "id2", exact, "b")}, "h", "id1", want{}},
		{"other host", []logline.Line{lnID("other", "web", "id1", exact, "a")}, "h", "id1", want{}},
		{"same ts, higher row decides (match)", []logline.Line{lnID("h", "web", "id2", exact, "a"), lnID("h", "web", "id1", exact, "b")}, "h", "id1", want{true, exact}},
		{"same ts, higher row decides (no match)", []logline.Line{lnID("h", "web", "id1", exact, "a"), lnID("h", "web", "id2", exact, "b")}, "h", "id1", want{}},
		{"empty ID", []logline.Line{lnID("h", "web", "", exact, "a")}, "h", "", want{}},
		{"case sensitive", []logline.Line{lnID("h", "web", "ABC", exact, "a")}, "h", "abc", want{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, _ := openTemp(t)
			if len(c.lines) > 0 {
				if err := s.Append(c.lines...); err != nil {
					t.Fatal(err)
				}
			}
			got, ok, err := s.Latest(bg, c.host, "web", c.id)
			if err != nil || ok != c.want.ok || (ok && !got.Equal(c.want.ts)) {
				t.Errorf("Latest = %v, %v, %v; want %v, %v", got, ok, err, c.want.ts, c.want.ok)
			}
			if ok && got.Location() != time.UTC {
				t.Errorf("location = %v", got.Location())
			}
		})
	}
}

func latestCost(t *testing.T, n int, id string) int {
	s, _ := openTemp(t)
	for i := 0; i < n; i += 500 {
		var b []logline.Line
		for j := i; j < min(i+500, n); j++ {
			b = append(b, lnID(fmt.Sprint("h", j%2), "web", "id1", t0.Add(time.Duration(j)*time.Second), "x"))
		}
		if err := s.Append(b...); err != nil {
			t.Fatal(err)
		}
	}
	before := pagesRead(t, s)
	if _, _, err := s.Latest(bg, "h0", "web", id); err != nil {
		t.Fatal(err)
	}
	return pagesRead(t, s) - before
}

func TestLatestReadsFewPages(t *testing.T) {
	for _, id := range []string{"id1", "nope"} {
		small, large := latestCost(t, 2000, id), latestCost(t, 100000, id)
		t.Logf("id %s: pages read: 2000 lines = %d, 100000 lines = %d", id, small, large)
		if small <= 0 || large >= 3*small {
			t.Errorf("id %s: pages read grow with the store: %d then %d", id, small, large)
		}
	}
}

// ---- Size limit (ADR 0043) ----

func TestUsed(t *testing.T) {
	s, path := openTemp(t)
	empty, err := s.Used(bg)
	if err != nil || empty <= 0 {
		t.Fatalf("new store Used = %d, %v", empty, err)
	}
	text := strings.Repeat("t", 200)
	for i := 0; i < 20000; i += 500 {
		var b []logline.Line
		for j := i; j < i+500; j++ {
			b = append(b, ln("h", "web", t0.Add(time.Duration(j)*time.Millisecond), text))
		}
		if err := s.Append(b...); err != nil {
			t.Fatal(err)
		}
	}
	full, err := s.Used(bg)
	if err != nil || full < empty+4000000 {
		t.Fatalf("Used after 20000 lines = %d (new %d), %v", full, empty, err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.DeleteBefore(bg, t0.Add(time.Hour)); err != nil || n != 20000 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	after, err := s.Used(bg)
	if err != nil || after > empty+16<<10 {
		t.Errorf("Used after deleting everything = %d, new store %d, %v", after, empty, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Size() < before.Size() {
		t.Errorf("file shrank from %d to %d", before.Size(), fi.Size())
	}
}

// appendTexts stores n lines of one pair at start+i, each with text prefix+i.
func appendTexts(t *testing.T, s *Store, host, c string, start time.Time, prefix string, n int) {
	t.Helper()
	text := strings.Repeat("t", 200)
	for i := 0; i < n; i += 500 {
		var b []logline.Line
		for j := i; j < min(i+500, n); j++ {
			b = append(b, ln(host, c, start.Add(time.Duration(j)*time.Millisecond), fmt.Sprint(prefix, j, text)))
		}
		if err := s.Append(b...); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDeleteOldestOrder(t *testing.T) {
	s, _ := openTemp(t)
	used := func() int64 {
		u, err := s.Used(bg)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	appendTexts(t, s, "h1", "a", t0, "A", 1500)
	uA := used()
	appendTexts(t, s, "h2", "b", t0.Add(-time.Hour), "B", 1500)
	uB := used()
	appendTexts(t, s, "h1", "a", t0.Add(time.Hour), "C", 1500)
	u := used()
	n, err := s.DeleteOldest(bg, u-(uB-uA))
	if err != nil || n <= 0 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	remain := map[byte]int{}
	for _, p := range [][2]string{{"h1", "a"}, {"h2", "b"}} {
		got, err := s.Last(bg, p[0], p[1], time.Time{}, 5000)
		if err != nil {
			t.Fatal(err)
		}
		for _, l := range got {
			remain[l.Text[0]]++
		}
	}
	if remain['C'] != 1500 {
		t.Errorf("C lines left = %d, want 1500", remain['C'])
	}
	if int64(remain['A']+remain['B']+remain['C']) != 4500-n {
		t.Errorf("lines left = %v, deleted %d", remain, n)
	}
	if remain['A'] == 1500 {
		t.Errorf("no line of A deleted: %v", remain)
	}
	if remain['B'] < 1500 && remain['A'] != 0 {
		t.Errorf("B lines deleted while A lines remain: %v", remain)
	}
	if after := used(); after > u-(uB-uA) {
		t.Errorf("Used = %d, over the limit %d", after, u-(uB-uA))
	}
}

func TestDeleteOldestBounds(t *testing.T) {
	s, _ := openTemp(t)
	if n, err := s.DeleteOldest(bg, 1); err != nil || n != 0 {
		t.Errorf("empty store: deleted %d, %v", n, err)
	}
	appendTexts(t, s, "h1", "a", t0, "A", 3000)
	u, err := s.Used(bg)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := s.DeleteOldest(bg, u); err != nil || n != 0 {
		t.Errorf("at the bound: deleted %d, %v", n, err)
	}
	if n, err := s.DeleteOldest(bg, u-1); err != nil || n < 1 || n > 1000 {
		t.Errorf("past the bound: deleted %d, %v", n, err)
	}
	for _, m := range []int64{0, -5} {
		if _, err := s.DeleteOldest(bg, m); err == nil {
			t.Errorf("max %d: no error", m)
		}
	}
	if _, err := s.DeleteOldest(bg, 1); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Last(bg, "", "a", time.Time{}, 10); err != nil || len(got) != 0 {
		t.Errorf("lines left: %d, %v", len(got), err)
	}
}

func TestDeleteOldestCancelled(t *testing.T) {
	s, _ := openTemp(t)
	appendTexts(t, s, "h1", "a", t0, "A", 100)
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if _, err := s.DeleteOldest(ctx, 1); err == nil {
		t.Error("no error")
	}
	if err := s.Send(ln("h1", "a", t0, "after")); err != nil {
		t.Errorf("Send after: %v", err)
	}
}

func TestDeleteOldestReadsFewPages(t *testing.T) {
	cost := func(n int) int {
		s, _ := openTemp(t)
		fill(t, s, n, t0)
		u, err := s.Used(bg)
		if err != nil {
			t.Fatal(err)
		}
		before := pagesRead(t, s)
		if d, err := s.DeleteOldest(bg, u-1); err != nil || d != deleteBatch {
			t.Fatalf("deleted %d, %v", d, err)
		}
		return pagesRead(t, s) - before
	}
	small, large := cost(2000), cost(100000)
	t.Logf("pages read: 2000 lines = %d, 100000 lines = %d", small, large)
	if small == 0 || large >= 3*small {
		t.Errorf("pages read grow with the table: %d then %d", small, large)
	}
}

func TestTrimPlan(t *testing.T) {
	s, _ := openTemp(t)
	rows, err := s.db.QueryContext(bg, "EXPLAIN QUERY PLAN "+trimSQL, 10)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	p := strings.Join(plan, "\n")
	t.Logf("plan:\n%s", p)
	for _, want := range []string{"SCAN lines", "SEARCH lines USING INTEGER PRIMARY KEY"} {
		if !strings.Contains(p, want) {
			t.Errorf("plan lacks %q", want)
		}
	}
	for _, bad := range []string{"TEMP B-TREE", "COVERING INDEX"} {
		if strings.Contains(p, bad) {
			t.Errorf("plan has %q", bad)
		}
	}
}

func TestSendDuringLargeTrim(t *testing.T) {
	s, path := openTemp(t)
	base, err := s.Used(bg)
	if err != nil {
		t.Fatal(err)
	}
	fill(t, s, 100000, t0)
	done := make(chan struct{})
	var delN int64
	var delErr error
	go func() {
		defer close(done)
		delN, delErr = s.DeleteOldest(bg, base+64<<10)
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
	if delErr != nil || delN < 99000 {
		t.Fatalf("deleted %d, %v", delN, delErr)
	}
	t.Logf("sends finished during the trim: %d", during)
	if during < 10 {
		t.Errorf("only %d sends finished during the trim", during)
	}
	// The lines stored last are the ones kept: the stored sent lines are a suffix.
	got, err := s.Last(bg, "hs", "sent", time.Time{}, sent+1)
	if err != nil || len(got) == 0 {
		t.Fatalf("stored %d of %d sent lines, %v", len(got), sent, err)
	}
	for i, l := range got {
		// Last returns the newest n in time order, so got ends with the last sent line.
		if want := t0.Add(2*time.Hour + time.Duration(sent-len(got)+i)); !l.Time.Equal(want) {
			t.Fatalf("stored sent lines are not the last ones: got[%d] = %s, want %s", i, l.Time, want)
		}
	}
	fi, err := os.Stat(path + "-wal")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("-wal size: %d bytes", fi.Size())
	if fi.Size() >= 16<<20 {
		t.Errorf("-wal is %d bytes", fi.Size())
	}
}

func TestFileSizeLevelsOffBySize(t *testing.T) {
	s, path := openTemp(t)
	const max = 8 << 20
	id := strings.Repeat("c", 64)
	text := strings.Repeat("t", 200)
	size := func() int64 {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	var after4 int64
	for round := 0; round < 8; round++ {
		base := t0.Add(time.Duration(round) * time.Hour)
		for i := 0; i < 20000; i += 500 {
			var b []logline.Line
			for j := i; j < i+500; j++ {
				l := ln("h", "web", base.Add(time.Duration(j)*time.Millisecond), text)
				l.ContainerID = id
				b = append(b, l)
			}
			if err := s.Append(b...); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.DeleteOldest(bg, max); err != nil {
			t.Fatal(err)
		}
		if u, err := s.Used(bg); err != nil || u > max {
			t.Fatalf("round %d: Used = %d, %v", round, u, err)
		}
		if round == 3 {
			after4 = size()
		}
	}
	after8 := size()
	t.Logf("file size: after round 4 = %d, after round 8 = %d", after4, after8)
	if float64(after8) > 1.1*float64(after4) {
		t.Errorf("file kept growing: %d then %d", after4, after8)
	}
}

// ---- Add, LastID and After (ADR 0032) ----

func add(t *testing.T, s *Store, l logline.Line) int64 {
	t.Helper()
	id, err := s.Add(l)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAddSaysWhatItStored(t *testing.T) {
	s, _ := openTemp(t)
	if got := s.LastID(); got != 0 {
		t.Errorf("LastID of an empty store = %d", got)
	}
	first := rl(1, nil)
	if id := add(t, s, first); id != 1 {
		t.Errorf("first line: id %d", id)
	}
	if id := add(t, s, first); id != 0 || s.LastID() != 1 {
		t.Errorf("a repeat: id %d, last %d; want 0 and 1", id, s.LastID())
	}
	if id := add(t, s, rl(2, nil)); id != 2 || s.LastID() != 2 {
		t.Errorf("its twin: id %d, last %d; want 2 and 2", id, s.LastID())
	}
	bad := first
	bad.Time = time.Time{}
	if id, err := s.Add(bad); id != 0 || !errors.Is(err, logline.ErrRefused) || s.LastID() != 2 {
		t.Errorf("a refused line: id %d, %v, last %d", id, err, s.LastID())
	}
}

// SQLite gives the id of a deleted newest line to the next one. A page that
// follows would take the new line for the old one.
func TestIDsAreNotReused(t *testing.T) {
	s, path := openTemp(t)
	for i := range 3 {
		add(t, s, ln("h", "web", t0.Add(time.Duration(i)), "old"))
	}
	empty := func(s *Store) {
		t.Helper()
		if _, err := s.DeleteBefore(bg, t0.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	empty(s)
	if id := add(t, s, ln("h", "web", t0, "new")); id != 4 {
		t.Errorf("id after deleting 1 to 3 = %d, want 4", id)
	}
	// The same for lines that were there when the store was opened.
	s.Close()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	empty(s)
	if last, id := s.LastID(), add(t, s, ln("h", "web", t0, "newer")); last != 4 || id != 5 {
		t.Errorf("after opening again: last %d, id %d; want 4 and 5", last, id)
	}
}

func TestAfter(t *testing.T) {
	s, _ := openTemp(t)
	// Stored in this order; their times go the other way.
	for i, l := range []logline.Line{
		ln("a", "web", t0.Add(9), "1"), ln("b", "web", t0.Add(8), "2"), ln("a", "db", t0.Add(7), "3"),
		ln("a", "web", t0.Add(6), "4"), ln("a", "web", t0.Add(5), "5"),
	} {
		if id := add(t, s, l); id != int64(i+1) {
			t.Fatalf("id = %d", id)
		}
	}
	for _, tc := range []struct {
		host        string
		after, upTo int64
		n, size     int
		want        string
		reached     int64
	}{
		{"", 0, 5, 10, 100, "[1 2 4 5]", 5},
		{"a", 0, 5, 10, 100, "[1 4 5]", 5},
		{"", 1, 4, 10, 100, "[2 4]", 4},
		{"", 0, 5, 2, 100, "[1 2]", 2},
		{"", 5, 5, 10, 100, "[]", 5},
		{"none", 0, 5, 10, 100, "[]", 5},
		// Each text is one byte long. The line that reaches the size is the last.
		{"", 0, 5, 10, 3, "[1 2 4]", 4},
		{"", 0, 5, 10, 1, "[1]", 1},
		{"", 2, 4, 10, 1, "[4]", 4},
	} {
		got, reached, err := s.After(bg, tc.host, "web", tc.after, tc.upTo, tc.n, tc.size)
		if err != nil || fmt.Sprint(texts(got)) != tc.want || reached != tc.reached {
			t.Errorf("%+v: %v up to %d, %v", tc, texts(got), reached, err)
		}
		for _, l := range got {
			if fmt.Sprint(l.ID) != l.Text {
				t.Errorf("line %s has id %d", l.Text, l.ID)
			}
		}
	}
}

func TestAfterPlan(t *testing.T) {
	s, _ := openTemp(t)
	var a, b, c int
	var plan string
	if err := s.db.QueryRow("EXPLAIN QUERY PLAN "+afterSQL, 0, 10, "web", "", 5).Scan(&a, &b, &c, &plan); err != nil {
		t.Fatal(err)
	}
	if plan != "SEARCH lines USING INTEGER PRIMARY KEY (rowid>? AND rowid<?)" {
		t.Errorf("plan = %s", plan)
	}
}

// Pages of long lines end early, in both orders, and paging on still gives every
// line once and in order: for one host, for two that are merged, and when many
// lines share a time.
func TestLongLinesPages(t *testing.T) {
	const size = PageBytes/3 + 1 // three to a page
	s, _ := openTemp(t)
	var want []string
	for i := range 14 {
		// Host b has short lines between the long ones of a, and the last six lines
		// share one time.
		host, text := "a", fmt.Sprintf("%02d", i)
		want = append(want, text)
		if i%3 == 1 {
			host = "b"
		} else {
			text += strings.Repeat("x", size)
		}
		add(t, s, ln(host, "web", t0.Add(time.Duration(min(i, 8))), text))
	}
	type read func(context.Context, string, string, time.Time, time.Time, Cursor, int) ([]logline.Line, Cursor, error)
	for name, read := range map[string]read{"oldest first": s.Between, "newest first": s.BetweenNewest} {
		for _, host := range []string{"", "a"} {
			var got []string
			var at Cursor
			pages := 0
			for more := true; more; pages++ {
				ls, next, err := read(bg, host, "web", time.Time{}, time.Time{}, at, 10)
				if err != nil {
					t.Fatal(err)
				}
				long := 0
				for _, l := range ls {
					got = append(got, l.Text[:2])
					if len(l.Text) > 2 {
						long++
					}
				}
				if long > 3 {
					t.Errorf("%s, host %q: %d long lines in one page", name, host, long)
				}
				at, more = next, Full(ls, 10)
			}
			var all []string
			for i, text := range want {
				if host == "" || i%3 != 1 {
					all = append(all, text)
				}
			}
			if name == "newest first" {
				slices.Reverse(all)
			}
			if !slices.Equal(got, all) {
				t.Errorf("%s, host %q: %v, want %v", name, host, got, all)
			}
			if pages < 3 {
				t.Errorf("%s, host %q: %d pages", name, host, pages)
			}
		}
	}
}

// deploy/update.sh reads this file at a release's tag, to see whether the store
// needs a copy before an update (ADR 0086). It must say what the code does.
func TestStoreFormatFile(t *testing.T) {
	got, err := os.ReadFile("../../deploy/store-format")
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%d\n", schemaVersion); string(got) != want {
		t.Errorf("deploy/store-format holds %q, and schemaVersion is %d: want %q", got, schemaVersion, want)
	}
}
