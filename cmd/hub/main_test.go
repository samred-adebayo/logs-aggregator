package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/hub"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
	"github.com/samred-adebayo/logs-aggregator/internal/store"
)

type safeBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *safeBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func TestParseFlags(t *testing.T) {
	addr, db, err := parseFlags(nil, io.Discard)
	if err != nil || addr != "127.0.0.1:7070" || db != "logs.db" {
		t.Errorf("default = %q, %q, %v", addr, db, err)
	}
	addr, db, err = parseFlags([]string{"-addr", "127.0.0.1:9000", "-db", "/x/y.db"}, io.Discard)
	if err != nil || addr != "127.0.0.1:9000" || db != "/x/y.db" {
		t.Errorf("flags = %q, %q, %v", addr, db, err)
	}
	if _, _, err = parseFlags([]string{"extra"}, io.Discard); err == nil {
		t.Error("extra arg: no error")
	}
}

// startHub runs the hub on a free port and returns its address.
func startHub(t *testing.T, db string, out, errb *safeBuf) (addr string, cancel context.CancelFunc, codes chan int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	codes = make(chan int, 1)
	go func() { codes <- run(ctx, []string{"-addr", "127.0.0.1:0", "-db", db}, out, errb) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s := errb.String()
		if i := strings.Index(s, "listening on "); i >= 0 && strings.Contains(s[i:], "\n") {
			rest := s[i+len("listening on "):]
			return strings.TrimSpace(rest[:strings.Index(rest, "\n")]), cancel, codes
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("hub never listened")
	return
}

func tempDB(t *testing.T) string { return filepath.Join(t.TempDir(), "t.db") }

func sendVia(t *testing.T, addr string, lines ...logline.Line) {
	t.Helper()
	c, err := hub.Dial(context.Background(), addr, func() {})
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range lines {
		if err := c.Send(l); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestServeStores(t *testing.T) {
	var out, errb safeBuf
	db := tempDB(t)
	addr, cancel, codes := startHub(t, db, &out, &errb)
	var want []logline.Line
	for i := 0; i < 3; i++ {
		want = append(want, logline.Line{Time: time.Date(2001, 2, 3, 4, 5, 6+i, 7, time.UTC), Container: "web", Stream: logstream.Stdout, Text: "hello"})
	}
	sendVia(t, addr, want...)
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var got []logline.Line
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if got, err = st.Last(context.Background(), "", "web", time.Time{}, 10); err != nil {
			t.Fatal(err)
		}
		if len(got) == 3 {
			break
		}
	}
	if len(got) != 3 {
		t.Fatalf("stored %d lines", len(got))
	}
	for i := range got {
		if got[i] != (logline.Line{Time: want[i].Time, Container: "web", Stream: logstream.Stdout, Text: "hello"}) {
			t.Errorf("line %d = %+v", i, got[i])
		}
	}
	cancel()
	if code := <-codes; code != 0 {
		t.Errorf("code = %d", code)
	}
	if out.String() != "" {
		t.Errorf("stdout = %q, want empty", out.String())
	}
}

func queryOut(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb safeBuf
	code := run(context.Background(), append([]string{"query"}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

func TestServeSurvivesRestart(t *testing.T) {
	db := tempDB(t)
	l1 := logline.Line{Time: time.Date(2026, 12, 6, 14, 0, 0, 1, time.UTC), Container: "web", Stream: logstream.Stdout, Text: "one"}
	l2 := logline.Line{Time: time.Date(2026, 12, 6, 14, 0, 1, 2, time.UTC), Container: "web", Stream: logstream.Stderr, Text: "two"}
	other := logline.Line{Time: time.Date(2026, 12, 6, 14, 0, 2, 0, time.UTC), Container: "db", Stream: logstream.Stdout, Text: "x"}
	var out, errb safeBuf
	addr, cancel, codes := startHub(t, db, &out, &errb)
	sendVia(t, addr, l1, other, l2)
	// wait until all three are stored
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if g, _ := st.Last(context.Background(), "", "web", time.Time{}, 10); len(g) == 2 {
			break
		}
	}
	st.Close()
	cancel()
	if code := <-codes; code != 0 {
		t.Fatalf("code = %d", code)
	}
	want := string(logline.Format(l1)) + string(logline.Format(l2))
	code, first, _ := queryOut(t, "-db", db, "-container", "web", "-n", "2")
	if code != 0 || first != want {
		t.Fatalf("first query = %d %q, want %q", code, first, want)
	}
	var out2, errb2 safeBuf
	_, cancel2, codes2 := startHub(t, db, &out2, &errb2)
	cancel2()
	if code := <-codes2; code != 0 {
		t.Fatalf("second code = %d", code)
	}
	_, second, _ := queryOut(t, "-db", db, "-container", "web", "-n", "2")
	if second != first {
		t.Errorf("second = %q, first = %q", second, first)
	}
}

func TestServeBadDB(t *testing.T) {
	var out, errb safeBuf
	db := filepath.Join(t.TempDir(), "nodir", "x.db")
	code := run(context.Background(), []string{"-addr", "127.0.0.1:0", "-db", db}, &out, &errb)
	s := errb.String()
	if code != 1 || !strings.HasPrefix(s, "hub: ") || strings.Count(s, "\n") != 1 || strings.Contains(s, "listening on") {
		t.Errorf("code = %d, stderr = %q", code, s)
	}
}

func seed(t *testing.T, lines ...logline.Line) string {
	t.Helper()
	db := tempDB(t)
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Append(lines...); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestQueryPrints(t *testing.T) {
	mk := func(h, m int, c, text string) logline.Line {
		return logline.Line{Time: time.Date(2026, 12, 6, h, m, 0, 0, time.UTC), Container: c, Stream: logstream.Stdout, Text: text}
	}
	early := mk(13, 59, "web", "early")
	a, b := mk(14, 0, "web", "a"), mk(15, 0, "web", "b")
	db := seed(t, early, a, mk(14, 30, "db", "other"), b)
	code, out, errs := queryOut(t, "-db", db, "-container", "web", "-since", "2026-12-06T14:00:00Z", "-n", "100")
	want := string(logline.Format(a)) + string(logline.Format(b))
	if code != 0 || out != want || errs != "" {
		t.Errorf("code = %d, out = %q, err = %q, want out %q", code, out, errs, want)
	}
}

func TestQueryHost(t *testing.T) {
	mk := func(i int, h string) logline.Line {
		return logline.Line{Time: time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC), Container: "web", Stream: logstream.Stdout, Text: h, Host: h}
	}
	a, b := mk(1, "a"), mk(2, "b")
	db := seed(t, a, b)
	_, out, _ := queryOut(t, "-db", db, "-container", "web", "-host", "a")
	if out != string(logline.Format(a)) {
		t.Errorf("host a = %q", out)
	}
	_, out, _ = queryOut(t, "-db", db, "-container", "web")
	if out != string(logline.Format(a))+string(logline.Format(b)) {
		t.Errorf("any host = %q", out)
	}
}

func TestQueryNoLines(t *testing.T) {
	db := seed(t, logline.Line{Time: time.Now(), Container: "web", Stream: logstream.Stdout, Text: "x"})
	code, out, errs := queryOut(t, "-db", db, "-container", "nothere")
	if code != 0 || out != "" || errs != "" {
		t.Errorf("code = %d, out = %q, err = %q", code, out, errs)
	}
}

func TestQueryMissingStore(t *testing.T) {
	db := tempDB(t)
	code, out, errs := queryOut(t, "-db", db, "-container", "web")
	if code != 1 || out != "" || strings.Count(errs, "\n") != 1 || !strings.Contains(errs, db) {
		t.Errorf("code = %d, out = %q, err = %q", code, out, errs)
	}
	if _, err := os.Stat(db); err == nil {
		t.Error("query created the file")
	}
}

func TestQueryBadFlags(t *testing.T) {
	db := tempDB(t)
	for _, args := range [][]string{
		{"-db", db},
		{"-db", db, "-container", "web", "-since", "yesterday"},
		{"-db", db, "-container", "web", "-n", "0"},
		{"-db", db, "-container", "web", "-n", "-5"},
		{"-db", db, "-container", "web", "extra"},
		{"-db", db, "-container", "web", "-nope"},
	} {
		if code, out, _ := queryOut(t, args...); code != 2 || out != "" {
			t.Errorf("%v: code = %d, out = %q", args, code, out)
		}
	}
}

func TestQuerySinceForms(t *testing.T) {
	mk := func(h, m, s, ns int) logline.Line {
		return logline.Line{Time: time.Date(2026, 12, 6, h, m, s, ns, time.UTC), Container: "web", Stream: logstream.Stdout, Text: "x"}
	}
	l0, l1, l2 := mk(14, 0, 0, 0), mk(14, 0, 0, 500_000_000), mk(14, 0, 1, 0)
	db := seed(t, mk(13, 0, 0, 0), l0, l1, l2)
	all := string(logline.Format(l0)) + string(logline.Format(l1)) + string(logline.Format(l2))
	cases := []struct{ since, want string }{
		{"2026-12-06T14:00:00Z", all},
		{"2026-12-06T14:00:00.5Z", string(logline.Format(l1)) + string(logline.Format(l2))},
		{"2026-12-06T16:00:00+02:00", all},
	}
	for _, c := range cases {
		code, out, _ := queryOut(t, "-db", db, "-container", "web", "-since", c.since)
		if code != 0 || out != c.want {
			t.Errorf("%s: code = %d, out = %q", c.since, code, out)
		}
	}
}

func TestRunCancel(t *testing.T) {
	var out, errb safeBuf
	addr, cancel, codes := startHub(t, tempDB(t), &out, &errb)
	c, err := hub.Dial(context.Background(), addr, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	cancel()
	select {
	case code := <-codes:
		if code != 0 {
			t.Errorf("code = %d", code)
		}
	case <-time.After(time.Second):
		t.Fatal("run did not return within 1s")
	}
}

func TestRunListenError(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	var out, errb safeBuf
	code := run(context.Background(), []string{"-addr", lis.Addr().String(), "-db", tempDB(t)}, &out, &errb)
	s := errb.String()
	if code != 1 || !strings.HasPrefix(s, "hub: ") || strings.Count(s, "\n") != 1 {
		t.Errorf("code = %d, stderr = %q", code, s)
	}
}

func TestRunLoopback(t *testing.T) {
	for _, addr := range []string{":7070", "0.0.0.0:7070"} {
		var out, errb safeBuf
		if code := run(context.Background(), []string{"-addr", addr, "-db", tempDB(t)}, &out, &errb); code != 2 {
			t.Errorf("%s: code = %d", addr, code)
		}
		if strings.Count(errb.String(), "\n") != 1 {
			t.Errorf("%s: stderr = %q", addr, errb.String())
		}
	}
}
