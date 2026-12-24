package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/enroll"
	"github.com/samred-adebayo/logs-aggregator/internal/hub"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
	"github.com/samred-adebayo/logs-aggregator/internal/store"
	"github.com/samred-adebayo/logs-aggregator/internal/version"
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
	c, err := parseFlags(nil, io.Discard)
	if err != nil || c.addr != "127.0.0.1:7070" || c.web != "127.0.0.1:7071" || c.db != "logs.db" || c.retention != 720*time.Hour || c.tlsFile != "" {
		t.Errorf("default = %+v, %v", c, err)
	}
	c, err = parseFlags([]string{"-addr", "127.0.0.1:9000", "-web", "127.0.0.1:9001", "-db", "/x/y.db", "-retention", "14d", "-tls-file", "/x/hub.pem"}, io.Discard)
	if err != nil || c.addr != "127.0.0.1:9000" || c.web != "127.0.0.1:9001" || c.db != "/x/y.db" || c.retention != 14*24*time.Hour || c.tlsFile != "/x/hub.pem" {
		t.Errorf("flags = %+v, %v", c, err)
	}
	if _, err = parseFlags([]string{"extra"}, io.Discard); err == nil {
		t.Error("extra arg: no error")
	}
	if c, err = parseFlags(nil, io.Discard); err != nil || c.maxSize != 0 {
		t.Errorf("default maxSize = %d, %v", c.maxSize, err)
	}
	if c, err = parseFlags([]string{"-max-size", "5GiB"}, io.Discard); err != nil || c.maxSize != 5<<30 {
		t.Errorf("-max-size 5GiB = %d, %v", c.maxSize, err)
	}
	var sizeErr safeBuf
	if _, err = parseFlags([]string{"-max-size", "63MiB"}, &sizeErr); err == nil || !strings.Contains(sizeErr.String(), "-max-size") || !strings.Contains(sizeErr.String(), "usage:") {
		t.Errorf("bad max-size: err = %v, stderr = %q", err, sizeErr.String())
	}
	var errb safeBuf
	if _, err = parseFlags([]string{"-retention", "59m"}, &errb); err == nil || !strings.Contains(errb.String(), "-retention") || !strings.Contains(errb.String(), "usage:") {
		t.Errorf("bad retention: err = %v, stderr = %q", err, errb.String())
	}
}

func TestVersion(t *testing.T) {
	old := version.Version
	t.Cleanup(func() { version.Version = old })
	for _, v := range []string{old, "v1.2.3"} {
		version.Version = v
		var out, errb safeBuf
		if code := run(context.Background(), []string{"-version"}, &out, &errb); code != 0 || out.String() != "logs-aggregator "+v+"\n" || errb.String() != "" {
			t.Errorf("code = %d, stdout = %q, stderr = %q", code, out.String(), errb.String())
		}
	}
}

func TestParseRetention(t *testing.T) {
	good := map[string]time.Duration{
		"30d": 720 * time.Hour, "36h": 36 * time.Hour, "1h": time.Hour, "0": 0, "0d": 0, "36500d": 36500 * 24 * time.Hour,
	}
	for in, want := range good {
		if got, err := parseRetention(in); err != nil || got != want {
			t.Errorf("%q = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "d", "-1d", "-5h", "30", "59m", "1.5d", "36501d", "99999999999999999999d", "3000000000d"} {
		if got, err := parseRetention(in); err == nil {
			t.Errorf("%q = %v, want an error", in, got)
		}
	}
}

func TestRunBadRetention(t *testing.T) {
	db := tempDB(t)
	var out, errb safeBuf
	if code := run(context.Background(), []string{"-addr", "127.0.0.1:0", "-db", db, "-retention", "14m"}, &out, &errb); code != 2 {
		t.Errorf("code = %d", code)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Errorf("store file made: %v", err)
	}
	if !strings.Contains(errb.String(), "-retention") {
		t.Errorf("stderr = %q", errb.String())
	}
}

// startHub runs the hub on a free port and returns its address.
// It passes -retention 0 before extra, so the start-up clean-up does not delete
// the fixed-date lines of the tests; a repeated flag takes its last value.
func startHub(t *testing.T, db string, out, errb *safeBuf, extra ...string) (addr string, cancel context.CancelFunc, codes chan int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	codes = make(chan int, 1)
	go func() {
		codes <- run(ctx, append([]string{"-addr", "127.0.0.1:0", "-web", "127.0.0.1:0", "-db", db, "-retention", "0"}, extra...), out, errb)
	}()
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
	c := hub.Dial(context.Background(), addr, io.Discard)
	for _, l := range lines {
		if err := c.Send(l); err != nil {
			t.Fatal(err)
		}
	}
	dctx, dcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer dcancel()
	if err := c.Drain(dctx); err != nil {
		t.Fatal(err)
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
		if got[i] != (logline.Line{Time: want[i].Time, Container: "web", Stream: logstream.Stdout, Text: "hello", ID: int64(i + 1)}) {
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
	c := hub.Dial(context.Background(), addr, io.Discard)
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

// webAddr reads the web address from the hub's start lines.
func webAddr(t *testing.T, errb *safeBuf) string {
	t.Helper()
	s := errb.String()
	i := strings.Index(s, "web page on http://")
	if i < 0 {
		t.Fatalf("no web line in %q", s)
	}
	rest := s[i+len("web page on http://"):]
	return strings.TrimSpace(rest[:strings.Index(rest, "\n")])
}

type webLines struct {
	Lines []struct {
		Text       string `json:"text"`
		TextBase64 string `json:"text_base64"`
	} `json:"lines"`
	Next *string `json:"next"`
}

// waitLines polls the web API until the container has n lines.
func waitLines(t *testing.T, web, container string, n int) webLines {
	t.Helper()
	var r webLines
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		resp, err := http.Get("http://" + web + "/api/lines?limit=1000&container=" + container)
		if err != nil {
			t.Fatal(err)
		}
		r = webLines{}
		err = json.NewDecoder(resp.Body).Decode(&r)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 200 {
			t.Fatalf("status %d, err %v", resp.StatusCode, err)
		}
		if len(r.Lines) == n {
			return r
		}
	}
	t.Fatalf("web API never showed %d lines, last %d", n, len(r.Lines))
	return r
}

func TestWebServes(t *testing.T) {
	var out, errb safeBuf
	addr, cancel, codes := startHub(t, tempDB(t), &out, &errb)
	web := webAddr(t, &errb)
	at := time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)
	sendVia(t, addr,
		logline.Line{Time: at, Container: "web", Host: "h", Stream: logstream.Stdout, Text: "hello"},
		logline.Line{Time: at.Add(1), Container: "web", Host: "h", Stream: logstream.Stderr, Text: "\xff\xfe raw"})
	r := waitLines(t, web, "web", 2)
	if r.Lines[0].Text != "hello" || r.Lines[0].TextBase64 != "" || r.Lines[1].Text != "\uFFFD\uFFFD raw" || r.Lines[1].TextBase64 != "//4gcmF3" {
		t.Errorf("lines = %+v", r.Lines)
	}
	resp, err := http.Get("http://" + web + "/api/containers")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.TrimSpace(string(body)) != `{"containers":[{"host":"h","container":"web"}]}` {
		t.Errorf("containers = %s", body)
	}
	cancel()
	if code := <-codes; code != 0 {
		t.Errorf("code = %d", code)
	}
}

// TestBuiltHubServesPage builds the real program and runs it from an empty
// folder with no environment: the page must come from inside the binary.
func TestBuiltHubServesPage(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "hub")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	var errb safeBuf
	cmd := exec.Command(bin, "-addr", "127.0.0.1:0", "-web", "127.0.0.1:0", "-db", tempDB(t))
	cmd.Dir, cmd.Env, cmd.Stderr = t.TempDir(), []string{}, &errb
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	t.Cleanup(func() { cmd.Process.Kill() })
	for deadline := time.Now().Add(10 * time.Second); strings.Count(errb.String(), "\n") < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("hub never started: %q", errb.String())
		}
	}
	base := "http://" + webAddr(t, &errb)
	fetch := func(p string) string {
		resp, err := http.Get(base + p)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != 200 || len(body) == 0 {
			t.Errorf("%s: status %d, %d bytes, err %v", p, resp.StatusCode, len(body), err)
		}
		return string(body)
	}
	page := fetch("/")
	for _, want := range []string{"/assets/app.js", "/assets/app.css"} {
		if !strings.Contains(page, `"`+want+`"`) {
			t.Errorf("page does not name %s: %s", want, page)
		}
		fetch(want)
	}
	for _, font := range []string{"OpenMono-Regular", "OpenMono-Medium", "OpenMonoKinky-Medium"} {
		if body := fetch("/assets/" + font + ".woff2"); !strings.HasPrefix(body, "wOF2") {
			t.Errorf("%s is not a WOFF2 font", font)
		}
	}
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Errorf("exit: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("hub did not stop within 5s")
	}
}

func TestWebLoopback(t *testing.T) {
	for _, web := range []string{":7071", "0.0.0.0:7071", "192.168.1.2:7071", ""} {
		var out, errb safeBuf
		db := tempDB(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // if it does start
		code := run(ctx, []string{"-addr", "127.0.0.1:0", "-web", web, "-db", db}, &out, &errb)
		cancel()
		s := errb.String()
		if code != 2 || strings.Count(s, "\n") != 1 || !strings.Contains(s, "login") {
			t.Errorf("%q: code = %d, stderr = %q", web, code, s)
		}
		if _, err := os.Stat(db); err == nil {
			t.Errorf("%q: store file created", web)
		}
	}
}

func TestBadPasswordFile(t *testing.T) {
	dir := t.TempDir()
	open, damaged := filepath.Join(dir, "open"), filepath.Join(dir, "damaged")
	savePassword(t, open)
	if err := os.Chmod(open, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(damaged, []byte("pbkdf2-sha256$600000$x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{filepath.Join(dir, "missing"): "no such file", open: "chmod 600", damaged: "damaged"} {
		var out, errb safeBuf
		db := tempDB(t)
		code := run(context.Background(), []string{"-addr", "127.0.0.1:0", "-web", "127.0.0.1:0", "-db", db, "-password-file", path}, &out, &errb)
		s := errb.String()
		if code != 1 || strings.Count(s, "\n") != 1 || !strings.Contains(s, want) || !strings.Contains(s, path) {
			t.Errorf("%s: code = %d, stderr = %q", path, code, s)
		}
		if _, err := os.Stat(db); err == nil {
			t.Errorf("%s: store file created", path)
		}
	}
	// An unset variable must not mean "no login".
	var out, errb safeBuf
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second) // if it does start
	defer cancel()
	if code := run(ctx, []string{"-addr", "127.0.0.1:0", "-web", "127.0.0.1:0", "-db", tempDB(t), "-password-file", ""}, &out, &errb); code != 2 {
		t.Errorf("empty path: code = %d, stderr = %q", code, errb.String())
	}
}

func TestWebListenError(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	free, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := free.Addr().String()
	free.Close()
	var out, errb safeBuf
	code := run(context.Background(), []string{"-addr", addr, "-web", taken.Addr().String(), "-db", tempDB(t)}, &out, &errb)
	s := errb.String()
	if code != 1 || !strings.HasPrefix(s, "hub: ") || strings.Count(s, "\n") != 1 {
		t.Errorf("code = %d, stderr = %q", code, s)
	}
	again, err := net.Listen("tcp", addr)
	if err != nil {
		t.Errorf("gRPC port not released: %v", err)
	} else {
		again.Close()
	}
}

func TestRunCancelWeb(t *testing.T) {
	var out, errb safeBuf
	addr, cancel, codes := startHub(t, tempDB(t), &out, &errb)
	web := webAddr(t, &errb)
	c := hub.Dial(context.Background(), addr, io.Discard)
	defer c.Close()
	idle, err := net.Dial("tcp", web)
	if err != nil {
		t.Fatal(err)
	}
	defer idle.Close()
	cancel()
	select {
	case code := <-codes:
		if code != 0 {
			t.Errorf("code = %d", code)
		}
	case <-time.After(time.Second):
		t.Fatal("run did not return within 1s")
	}
	for _, a := range []string{addr, web} {
		if conn, err := net.DialTimeout("tcp", a, time.Second); err == nil {
			conn.Close()
			t.Errorf("%s still accepts connections", a)
		}
	}
}

func TestWebQuiet(t *testing.T) {
	var out, errb safeBuf
	addr, cancel, codes := startHub(t, tempDB(t), &out, &errb)
	web := webAddr(t, &errb)
	var lines []logline.Line
	for i := 0; i < 100; i++ {
		lines = append(lines, logline.Line{Time: time.Date(2026, 12, 6, 14, 0, 0, i, time.UTC), Container: "web", Stream: logstream.Stdout, Text: fmt.Sprint(i)})
	}
	sendVia(t, addr, lines...)
	waitLines(t, web, "web", 100)
	cancel()
	if code := <-codes; code != 0 {
		t.Errorf("code = %d", code)
	}
	s := errb.String()
	if out.String() != "" || strings.Count(s, "\n") != 3 || !strings.HasPrefix(s, "hub: listening on ") || !strings.Contains(s, "\nhub: web page on http://") || !strings.Contains(s, "\nhub: login is off") {
		t.Errorf("stdout = %q, stderr = %q", out.String(), s)
	}
}

// ---- retention ----

func old(text string) logline.Line {
	return logline.Line{Time: time.Date(2001, 2, 3, 4, 5, 6, 7, time.UTC), Container: "web", Stream: logstream.Stdout, Text: text}
}

func TestCleanUsesClock(t *testing.T) {
	db := tempDB(t)
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	mid := logline.Line{Time: base.Add(-12 * time.Hour), Container: "web", Stream: logstream.Stdout, Text: "mid"}
	newer := logline.Line{Time: base.Add(48 * time.Hour), Container: "web", Stream: logstream.Stdout, Text: "newer"}
	if err := st.Append(mid, newer); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	clock := base
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	tick := make(chan time.Time)
	var errb safeBuf
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); clean(ctx, st, 24*time.Hour, tick, 0, nil, now, &errb) }()
	waitText := func(want ...string) {
		t.Helper()
		var got []string
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			ls, err := st.Last(context.Background(), "", "web", time.Time{}, 10)
			if err != nil {
				t.Fatal(err)
			}
			got = got[:0]
			for _, l := range ls {
				got = append(got, l.Text)
			}
			if strings.Join(got, ",") == strings.Join(want, ",") {
				return
			}
		}
		t.Fatalf("lines = %v, want %v", got, want)
	}
	// the first clean-up (cutoff base-24h) keeps "mid"
	tick <- time.Time{} // returns only once the first clean-up is over
	waitText("mid", "newer")
	mu.Lock()
	clock = base.Add(24 * time.Hour) // cutoff is now base: "mid" is older
	mu.Unlock()
	tick <- time.Time{}
	waitText("newer")
	cancel()
	<-done
	code, out, _ := queryOut(t, "-db", db, "-container", "web")
	if code != 0 || out != string(logline.Format(newer)) {
		t.Errorf("query = %d %q", code, out)
	}
}

func TestCleanMessages(t *testing.T) {
	fixed := func() time.Time { return time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC) }
	// run1 makes two clean-ups: the first, and one when the tick arrives. It
	// waits until errb holds wantLines lines before it cancels, because a cancel
	// during the second clean-up would silence its message.
	run1 := func(st *store.Store, ctx context.Context, wantLines int) string {
		var errb safeBuf
		tick := make(chan time.Time)
		c, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); clean(c, st, 24*time.Hour, tick, 0, nil, fixed, &errb) }()
		tick <- time.Time{} // the first clean-up is over once the loop takes this
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && strings.Count(errb.String(), "\n") < wantLines; time.Sleep(time.Millisecond) {
		}
		cancel()
		<-done
		return errb.String()
	}
	open := func() *store.Store {
		st, err := store.Open(tempDB(t))
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	// many lines go: exactly one message (the second clean-up deletes nothing)
	st := open()
	var many []logline.Line
	for i := 0; i < 2500; i++ {
		l := old("x")
		l.Time = l.Time.Add(time.Duration(i))
		many = append(many, l)
	}
	if err := st.Append(many...); err != nil {
		t.Fatal(err)
	}
	if s := run1(st, context.Background(), 1); s != "hub: deleted 2500 lines from before 2026-12-15T00:00:00Z\n" {
		t.Errorf("many: %q", s)
	}
	// nothing goes: nothing written
	if s := run1(st, context.Background(), 0); s != "" {
		t.Errorf("nothing: %q", s)
	}
	// a store error: run1 makes two clean-ups (the first, then one for the tick),
	// each writing one clean-up line and no "deleted" line
	st.Close()
	s := run1(st, context.Background(), 2)
	if !strings.HasPrefix(s, "hub: clean-up: ") || strings.Count(s, "\n") != 2 || strings.Contains(s, "deleted") {
		t.Errorf("error: %q", s)
	}
	// a cancelled context: nothing
	st2 := open()
	defer st2.Close()
	st2.Append(old("y"))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var errb safeBuf
	clean(ctx, st2, 24*time.Hour, make(chan time.Time), 0, nil, fixed, &errb)
	if errb.String() != "" {
		t.Errorf("cancel: %q", errb.String())
	}
}

func TestCountErrorsMessages(t *testing.T) {
	st, err := store.Open(tempDB(t))
	if err != nil {
		t.Fatal(err)
	}
	// run makes two passes: one at start, and one when the tick arrives.
	run := func(ctx context.Context, wantLines int) string {
		var errb safeBuf
		tick := make(chan time.Time)
		c, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { defer close(done); countErrors(c, st, tick, &errb) }()
		select {
		case tick <- time.Time{}: // the first pass is over once the loop takes this
		case <-time.After(5 * time.Second):
			t.Error("the tick was not taken")
		}
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && strings.Count(errb.String(), "\n") < wantLines; time.Sleep(time.Millisecond) {
		}
		cancel()
		<-done
		return errb.String()
	}
	if s := run(context.Background(), 0); s != "" {
		t.Errorf("an empty store: %q", s)
	}
	st.Close()
	s := run(context.Background(), 2)
	if lines := strings.SplitAfter(s, "\n"); len(lines) != 3 || !strings.HasPrefix(lines[0], "hub: counting errors: ") || !strings.HasPrefix(lines[1], "hub: counting errors: ") {
		t.Errorf("a closed store: %q", s)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var errb safeBuf
	countErrors(ctx, st, make(chan time.Time), &errb)
	if errb.String() != "" {
		t.Errorf("cancel: %q", errb.String())
	}
}

func TestRetentionOff(t *testing.T) {
	db := seed(t, old("ancient"))
	var out, errb safeBuf
	_, cancel, codes := startHub(t, db, &out, &errb, "-retention", "0")
	time.Sleep(100 * time.Millisecond)
	cancel()
	if code := <-codes; code != 0 {
		t.Fatalf("code = %d", code)
	}
	code, got, _ := queryOut(t, "-db", db, "-container", "web")
	if code != 0 || got != string(logline.Format(old("ancient"))) {
		t.Errorf("query = %d %q", code, got)
	}
	if strings.Contains(errb.String(), "deleted") {
		t.Errorf("stderr = %q", errb.String())
	}
}

func TestRetentionOn(t *testing.T) {
	cur := logline.Line{Time: time.Now(), Container: "web", Stream: logstream.Stdout, Text: "current"}
	db := seed(t, old("ancient"), cur)
	var out, errb safeBuf
	_, cancel, codes := startHub(t, db, &out, &errb, "-retention", "24h")
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && !strings.Contains(errb.String(), "deleted 1 lines"); time.Sleep(5 * time.Millisecond) {
	}
	cancel()
	if code := <-codes; code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, errb.String())
	}
	code, got, _ := queryOut(t, "-db", db, "-container", "web")
	if code != 0 || got != string(logline.Format(cur)) {
		t.Errorf("query = %d %q", code, got)
	}
	if !strings.Contains(errb.String(), "hub: deleted 1 lines from before ") {
		t.Errorf("stderr = %q", errb.String())
	}
}

// ---- TLS, tokens and revoking ----

// tlsFiles returns a TLS file path and a store path in one fresh folder.
func tlsFiles(t *testing.T) (pem, db string) {
	dir := t.TempDir()
	return filepath.Join(dir, "hub.pem"), filepath.Join(dir, "t.db")
}

func stopHub(t *testing.T, cancel context.CancelFunc, codes chan int) {
	t.Helper()
	cancel()
	select {
	case code := <-codes:
		if code != 0 {
			t.Errorf("code = %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not return within 5s")
	}
}

// makeToken runs `hub token` and returns the printed token.
func makeToken(t *testing.T, pem, db string) string {
	t.Helper()
	var out, errb safeBuf
	if code := run(context.Background(), []string{"token", "-tls-file", pem, "-db", db}, &out, &errb); code != 0 {
		t.Fatalf("hub token: code = %d, stderr = %q", code, errb.String())
	}
	return strings.TrimSpace(out.String())
}

func TestTLSRestart(t *testing.T) {
	pem, db := tlsFiles(t)
	var out, errb safeBuf
	_, cancel, codes := startHub(t, db, &out, &errb, "-tls-file", pem)
	fi, err := os.Stat(pem)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("stat = %v, %v", fi, err)
	}
	first, _ := os.ReadFile(pem)
	token := makeToken(t, pem, db)
	stopHub(t, cancel, codes)

	var out2, errb2 safeBuf
	addr, cancel2, codes2 := startHub(t, db, &out2, &errb2, "-tls-file", pem)
	again, _ := os.ReadFile(pem)
	if string(first) != string(again) {
		t.Error("the TLS file changed on restart")
	}
	secret, fp, err := enroll.ParseToken(token)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hub.Enroll(context.Background(), addr, fp, secret, "vps-1"); err != nil {
		t.Errorf("enrolling with a token from before the restart: %v", err)
	}
	stopHub(t, cancel2, codes2)
}

func TestNonLoopbackTLS(t *testing.T) {
	pem, db := tlsFiles(t)
	var out, errb safeBuf
	addr, cancel, codes := startHub(t, db, &out, &errb, "-addr", "0.0.0.0:0", "-tls-file", pem)
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	token := makeToken(t, pem, db)
	secret, fp, _ := enroll.ParseToken(token)
	if _, err := hub.Enroll(context.Background(), "127.0.0.1:"+port, fp, secret, "vps-1"); err != nil {
		t.Errorf("enrol on a non-loopback hub: %v", err)
	}
	stopHub(t, cancel, codes)

	// -web stays loopback-only even with TLS.
	var o, e safeBuf
	if code := run(context.Background(), []string{"-web", "0.0.0.0:0", "-tls-file", pem, "-db", db}, &o, &e); code != 2 || strings.Count(e.String(), "\n") != 1 {
		t.Errorf("non-loopback -web: code = %d, stderr = %q", code, e.String())
	}
}

func TestTLSFileDamaged(t *testing.T) {
	pem, db := tlsFiles(t)
	os.WriteFile(pem, []byte("junk"), 0o600)
	var out, errb safeBuf
	if code := run(context.Background(), []string{"-addr", "127.0.0.1:0", "-web", "127.0.0.1:0", "-db", db, "-tls-file", pem}, &out, &errb); code != 1 || strings.Count(errb.String(), "\n") != 1 {
		t.Errorf("code = %d, stderr = %q", code, errb.String())
	}
	if b, _ := os.ReadFile(pem); string(b) != "junk" {
		t.Error("damaged TLS file was replaced")
	}
}

var oneToken = regexp.MustCompile(`^lagg1\.[A-Za-z0-9_-]{43}\.[0-9a-f]{64}\n$`)

func TestTokenCommand(t *testing.T) {
	pem, db := tlsFiles(t)
	var o, e safeBuf
	_, cancel, codes := startHub(t, db, &o, &e, "-tls-file", pem)
	stopHub(t, cancel, codes)

	var out, errb safeBuf
	if code := run(context.Background(), []string{"token", "-tls-file", pem, "-db", db}, &out, &errb); code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, errb.String())
	}
	if !oneToken.MatchString(out.String()) {
		t.Errorf("stdout = %q", out.String())
	}
	secret, _, _ := enroll.ParseToken(strings.TrimSpace(out.String()))
	if strings.Contains(errb.String(), secret) || !strings.Contains(errb.String(), "expires") || strings.Count(errb.String(), "\n") != 1 {
		t.Errorf("stderr = %q", errb.String())
	}
	var out2, errb2 safeBuf
	run(context.Background(), []string{"token", "-tls-file", pem, "-db", db}, &out2, &errb2)
	if out2.String() == out.String() {
		t.Error("two tokens are equal")
	}

	// A missing store or TLS file exits 1 and creates nothing.
	dir := t.TempDir()
	for name, args := range map[string][]string{
		"no store":    {"token", "-tls-file", pem, "-db", filepath.Join(dir, "none.db")},
		"no TLS file": {"token", "-tls-file", filepath.Join(dir, "none.pem"), "-db", db},
	} {
		var o, e safeBuf
		if code := run(context.Background(), args, &o, &e); code != 1 || o.String() != "" || !strings.Contains(e.String(), "start the hub first") {
			t.Errorf("%s: code = %d, stdout = %q, stderr = %q", name, code, o.String(), e.String())
		}
		if ents, _ := os.ReadDir(dir); len(ents) != 0 {
			t.Errorf("%s: created %v", name, ents)
		}
	}
	var o3, e3 safeBuf
	if code := run(context.Background(), []string{"token", "-db", db}, &o3, &e3); code != 2 {
		t.Errorf("no -tls-file: code = %d", code)
	}
}

func TestRevokeCommand(t *testing.T) {
	pem, db := tlsFiles(t)
	var out, errb safeBuf
	addr, cancel, codes := startHub(t, db, &out, &errb, "-tls-file", pem)
	secret, fp, _ := enroll.ParseToken(makeToken(t, pem, db))
	key, err := hub.Enroll(context.Background(), addr, fp, secret, "vps-1")
	if err != nil {
		t.Fatal(err)
	}
	dctx, dcancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer dcancel()
	c := hub.DialTLS(context.Background(), addr, fp, key, io.Discard, func() {})
	if err := c.Send(logline.Line{Time: time.Unix(1, 0), Container: "web", Stream: logstream.Stdout, Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if err := c.Drain(dctx); err != nil {
		t.Fatalf("an enrolled agent was not accepted: %v", err)
	}
	c.Close()

	var o, e safeBuf
	if code := run(context.Background(), []string{"revoke", "-db", db, "vps-1"}, &o, &e); code != 0 {
		t.Fatalf("revoke: code = %d, stderr = %q", code, e.String())
	}
	if !strings.Contains(e.String(), "restart") {
		t.Errorf("stderr = %q", e.String())
	}
	refused := make(chan struct{})
	c2 := hub.DialTLS(context.Background(), addr, fp, key, io.Discard, func() { close(refused) })
	defer c2.Close()
	c2.Send(logline.Line{Time: time.Unix(2, 0), Container: "web", Stream: logstream.Stdout, Text: "y"})
	if err := c2.Drain(dctx); err == nil || !strings.Contains(err.Error(), "revoked") {
		t.Errorf("after revoke: %v", err)
	}
	select {
	case <-refused:
	default:
		t.Error("onRefused did not run")
	}
	var o2, e2 safeBuf
	if code := run(context.Background(), []string{"revoke", "-db", db, "vps-1"}, &o2, &e2); code != 1 || !strings.Contains(e2.String(), "enrolled hosts") {
		t.Errorf("second revoke: code = %d, stderr = %q", code, e2.String())
	}
	if code := run(context.Background(), []string{"revoke", "-db", db}, &o2, &e2); code != 2 {
		t.Errorf("no host: code = %d", code)
	}
	if code := run(context.Background(), []string{"revoke", "-db", filepath.Join(t.TempDir(), "none.db"), "x"}, &o2, &e2); code != 1 {
		t.Errorf("no store: code = %d", code)
	}
	stopHub(t, cancel, codes)
}

// ---- size limit (ADR 0043) ----

func TestParseMaxSize(t *testing.T) {
	good := map[string]int64{
		"0": 0, "0MiB": 0, "0GiB": 0, "64MiB": 67108864, "512MiB": 512 << 20, "5GiB": 5368709120, "2147483647GiB": 2147483647 << 30,
	}
	for in, want := range good {
		if got, err := parseMaxSize(in); err != nil || got != want {
			t.Errorf("%q = %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "5", "5GB", "5gib", "5 GiB", "-1GiB", "1.5GiB", "0x10MiB", "MiB", "63MiB", "2147483648GiB"} {
		if got, err := parseMaxSize(in); err == nil {
			t.Errorf("%q = %v, want an error", in, got)
		}
	}
}

func TestRunBadMaxSize(t *testing.T) {
	db := tempDB(t)
	var out, errb safeBuf
	if code := run(context.Background(), []string{"-addr", "127.0.0.1:0", "-db", db, "-max-size", "5GB"}, &out, &errb); code != 2 {
		t.Errorf("code = %d", code)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Errorf("store file made: %v", err)
	}
	if !strings.Contains(errb.String(), "-max-size") {
		t.Errorf("stderr = %q", errb.String())
	}
}

// addTexts stores n lines of 200 bytes at ts.
func addTexts(t *testing.T, st *store.Store, ts time.Time, n int) {
	t.Helper()
	text := strings.Repeat("t", 200)
	for i := 0; i < n; i += 500 {
		var b []logline.Line
		for j := i; j < min(i+500, n); j++ {
			b = append(b, logline.Line{Time: ts.Add(time.Duration(j)), Container: "web", Stream: logstream.Stdout, Text: text})
		}
		if err := st.Append(b...); err != nil {
			t.Fatal(err)
		}
	}
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(tempDB(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func waitLinesIn(t *testing.T, b *safeBuf, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && strings.Count(b.String(), "\n") < n; time.Sleep(time.Millisecond) {
	}
	if c := strings.Count(b.String(), "\n"); c != n {
		t.Fatalf("stderr has %d lines, want %d: %q", c, n, b.String())
	}
}

func TestCleanBySize(t *testing.T) {
	fixed := func() time.Time { return time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC) }
	ctx := context.Background()
	st := openStore(t)
	addTexts(t, st, fixed(), 3000)
	u, err := st.Used(ctx)
	if err != nil {
		t.Fatal(err)
	}
	limit := u - 1
	want := fmt.Sprintf("hub: deleted 1000 lines to keep the store under %s\n", formatSize(limit))
	var errb safeBuf
	tick := make(chan time.Time)
	c, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); clean(c, st, 0, nil, limit, tick, fixed, &errb) }()
	tick <- time.Time{} // returns once the first pass is over
	tick <- time.Time{} // returns once the pass for the first tick is over
	if s := errb.String(); s != want {
		t.Errorf("first pass: %q, want %q", s, want)
	}
	// more lines past the limit: one more message
	addTexts(t, st, fixed().Add(time.Hour), 1500)
	tick <- time.Time{}
	waitLinesIn(t, &errb, 2)
	if s := errb.String(); s != want+want {
		t.Errorf("second: %q", s)
	}
	cancel()
	<-done

	// a store error: one line per check
	st.Close()
	var errb2 safeBuf
	tick2 := make(chan time.Time)
	c2, cancel2 := context.WithCancel(ctx)
	done2 := make(chan struct{})
	go func() { defer close(done2); clean(c2, st, 0, nil, limit, tick2, fixed, &errb2) }()
	tick2 <- time.Time{}
	waitLinesIn(t, &errb2, 2)
	cancel2()
	<-done2
	if s := errb2.String(); strings.Count(s, "hub: clean-up: ") != 2 || strings.Contains(s, "deleted") {
		t.Errorf("error: %q", s)
	}

	// a cancelled context: nothing
	st3 := openStore(t)
	addTexts(t, st3, fixed(), 3000)
	cctx, ccancel := context.WithCancel(ctx)
	ccancel()
	var errb3 safeBuf
	clean(cctx, st3, 0, nil, 1, make(chan time.Time), fixed, &errb3)
	if errb3.String() != "" {
		t.Errorf("cancel: %q", errb3.String())
	}
}

func TestCleanAgeOff(t *testing.T) {
	fixed := func() time.Time { return time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC) }
	st := openStore(t)
	if err := st.Append(old("x")); err != nil {
		t.Fatal(err)
	}
	var errb safeBuf
	tick := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); clean(ctx, st, 0, nil, 1<<30, tick, fixed, &errb) }()
	tick <- time.Time{}
	tick <- time.Time{}
	got, err := st.Last(context.Background(), "", "web", time.Time{}, 10)
	if err != nil || len(got) != 1 {
		t.Errorf("lines = %d, %v", len(got), err)
	}
	if errb.String() != "" {
		t.Errorf("stderr = %q", errb.String())
	}
	cancel()
	<-done
}

func TestCleanAgeThenSize(t *testing.T) {
	fixed := func() time.Time { return time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC) }
	ref := openStore(t)
	addTexts(t, ref, fixed(), 3000)
	u, err := ref.Used(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	st := openStore(t)
	addTexts(t, st, time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC), 1200)
	addTexts(t, st, fixed(), 3000)
	var errb safeBuf
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); clean(ctx, st, 24*time.Hour, nil, u*9/10, nil, fixed, &errb) }()
	waitLinesIn(t, &errb, 2)
	cancel()
	<-done
	lines := strings.Split(strings.TrimSuffix(errb.String(), "\n"), "\n")
	if !strings.HasPrefix(lines[0], "hub: deleted 1200 lines from before ") || !strings.HasPrefix(lines[1], "hub: deleted ") || !strings.Contains(lines[1], " lines to keep the store under ") {
		t.Errorf("stderr = %q", errb.String())
	}
}

func TestMaxSizeOn(t *testing.T) {
	db := tempDB(t)
	st, err := store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	pad := strings.Repeat("p", 65536-8)
	now := time.Now()
	const total = 1300
	for i := 0; i < total; i += 100 {
		var b []logline.Line
		for j := i; j < i+100; j++ {
			b = append(b, logline.Line{Time: now.Add(time.Duration(j) * time.Microsecond), Container: "web", Stream: logstream.Stdout, Text: fmt.Sprintf("%07d%s", j, pad)})
		}
		if err := st.Append(b...); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	var out, errb safeBuf
	_, cancel, codes := startHub(t, db, &out, &errb, "-max-size", "64MiB")
	const msg = "hub: deleted 1000 lines to keep the store under 64MiB"
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline) && !strings.Contains(errb.String(), msg); time.Sleep(10 * time.Millisecond) {
	}
	cancel()
	if code := <-codes; code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, errb.String())
	}
	if !strings.Contains(errb.String(), msg) {
		t.Fatalf("stderr = %q", errb.String())
	}
	st, err = store.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if u, err := st.Used(context.Background()); err != nil || u > 64<<20 {
		t.Errorf("Used = %d, %v", u, err)
	}
	got, err := st.Last(context.Background(), "", "web", time.Time{}, 1)
	if err != nil || len(got) != 1 || !strings.HasPrefix(got[0].Text, fmt.Sprintf("%07d", total-1)) {
		t.Errorf("last = %v, %v", got, err)
	}
}

// ---- live tail (ADR 0032) ----

// follow opens a tab's stream and returns the texts that arrive. The channel
// closes when the hub ends it.
func follow(t *testing.T, web, container string) <-chan string {
	t.Helper()
	resp, err := http.Get("http://" + web + "/api/live?container=" + container)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	in := bufio.NewReader(resp.Body)
	if s, err := in.ReadString('\n'); err != nil || s != "event: ready\n" {
		t.Fatalf("stream starts with %q, %v", s, err)
	}
	texts := make(chan string, 1000)
	go func() {
		defer close(texts)
		for {
			s, err := in.ReadString('\n')
			if err != nil {
				return
			}
			data, ok := strings.CutPrefix(s, "data: ")
			if !ok {
				continue
			}
			var r webLines
			if err := json.Unmarshal([]byte(data), &r); err != nil {
				t.Error(err)
			}
			for _, l := range r.Lines {
				texts <- l.Text
			}
		}
	}()
	return texts
}

func nextText(t *testing.T, texts <-chan string) string {
	t.Helper()
	select {
	case s, ok := <-texts:
		if !ok {
			t.Fatal("the stream ended")
		}
		return s
	case <-time.After(time.Second):
		t.Fatal("no line within a second")
	}
	return ""
}

// The tail stands between the link and the store. An agent that restarts must
// still hear where it was, on both links, and what it sends again reaches no tab.
func TestLiveKeepsResume(t *testing.T) {
	for _, link := range []string{"plain", "tls"} {
		t.Run(link, func(t *testing.T) {
			pem, db := tlsFiles(t)
			var out, errb safeBuf
			var args []string
			if link == "tls" {
				args = []string{"-tls-file", pem}
			}
			addr, cancel, codes := startHub(t, db, &out, &errb, args...)
			dial := func() *hub.Client { return hub.Dial(context.Background(), addr, io.Discard) }
			if link == "tls" {
				secret, fp, err := enroll.ParseToken(makeToken(t, pem, db))
				if err != nil {
					t.Fatal(err)
				}
				key, err := hub.Enroll(context.Background(), addr, fp, secret, "h")
				if err != nil {
					t.Fatal(err)
				}
				dial = func() *hub.Client {
					return hub.DialTLS(context.Background(), addr, fp, key, io.Discard, func() {})
				}
			}
			texts := follow(t, webAddr(t, &errb), "web")
			at := time.Date(2026, 12, 20, 12, 0, 0, 5, time.UTC)
			l := func(n int) logline.Line {
				return logline.Line{Time: at.Add(time.Duration(n)), Container: "web", Host: "h", ContainerID: "id", Stream: logstream.Stdout, Text: fmt.Sprint(n), Occurrence: 1}
			}
			ctx, stop := context.WithTimeout(context.Background(), 10*time.Second)
			defer stop()
			say := func(c *hub.Client, ls ...logline.Line) {
				t.Helper()
				for _, l := range ls {
					if err := c.Send(l); err != nil {
						t.Fatal(err)
					}
				}
				if err := c.Drain(ctx); err != nil {
					t.Fatal(err)
				}
				c.Close()
			}
			say(dial(), l(1), l(2))

			again := dial()
			if got, err := again.Resume(ctx, "h", "web", "id"); err != nil || !got.Equal(at.Add(2)) {
				t.Errorf("resume = %v, %v; want %v", got, err, at.Add(2))
			}
			say(again, l(1), l(2), l(3))
			for _, want := range []string{"1", "2", "3"} {
				if got := nextText(t, texts); got != want {
					t.Errorf("the tab got %q, want %q", got, want)
				}
			}
			stopHub(t, cancel, codes)
			if rest, ok := <-texts; ok {
				t.Errorf("the tab also got %q", rest)
			}
		})
	}
}

func TestStopsWithTabsOpen(t *testing.T) {
	var out, errb safeBuf
	addr, cancel, codes := startHub(t, tempDB(t), &out, &errb)
	web := webAddr(t, &errb)
	one, two := follow(t, web, "web"), follow(t, web, "web")
	// And one that never reads.
	conn, err := net.Dial("tcp", web)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /api/live?container=web HTTP/1.1\r\nHost: %s\r\n\r\n", web)
	sendVia(t, addr, logline.Line{Time: time.Now(), Container: "web", Stream: logstream.Stdout, Text: "x"})
	nextText(t, one)
	nextText(t, two)
	began := time.Now()
	cancel()
	select {
	case code := <-codes:
		if code != 0 {
			t.Errorf("code = %d", code)
		}
	case <-time.After(time.Second):
		t.Fatal("the hub did not stop within 1s")
	}
	t.Logf("stopped in %v", time.Since(began))
	if s := errb.String(); out.String() != "" || strings.Count(s, "\n") != 3 {
		t.Errorf("the hub printed %q and %q", out.String(), s)
	}
}
