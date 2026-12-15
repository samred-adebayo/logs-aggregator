package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
)

func openTemp(t *testing.T) (*Store, string) {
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
			g.Time, tt.l.Time = time.Time{}, time.Time{}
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
	if v := userVersion(t, path); v != 1 {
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
	if _, err := db.Exec("PRAGMA user_version = 2"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	if _, err := Open(path); err == nil || !contains(err.Error(), "2") {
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
