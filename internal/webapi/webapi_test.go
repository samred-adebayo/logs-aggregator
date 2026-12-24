package webapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/live"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
	"github.com/samred-adebayo/logs-aggregator/internal/store"
	"github.com/samred-adebayo/logs-aggregator/internal/webauth"
	"github.com/samred-adebayo/logs-aggregator/web"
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

func newStore(t *testing.T, lines ...logline.Line) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Append(lines...); err != nil {
		t.Fatal(err)
	}
	return st
}

// handle is newHandler with a tail: in front of r if it is a store, and of an
// empty one otherwise.
func handle(r Reader, auth *webauth.Auth, errOut io.Writer) *handler {
	st, ok := r.(*store.Store)
	if !ok {
		return newHandler(r, live.New(nothing{}), auth, errOut)
	}
	return newHandler(r, live.New(st), auth, errOut)
}

type nothing struct{ live.Store }

func (nothing) LastID() int64 { return 0 }

var base = time.Date(2026, 12, 6, 14, 0, 0, 0, time.UTC)

func mk(host, container string, d time.Duration, text string) logline.Line {
	return logline.Line{Time: base.Add(d), Host: host, Container: container, Stream: logstream.Stdout, Text: text}
}

func get(t *testing.T, h http.Handler, target string, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("GET", "http://127.0.0.1:7071"+target, nil)
	req.Host = "127.0.0.1:7071"
	for i := 0; i+1 < len(hdr); i += 2 {
		if hdr[i] == "Host" {
			req.Host = hdr[i+1]
		} else {
			req.Header.Set(hdr[i], hdr[i+1])
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

type jsonLine struct {
	Time           string `json:"time"`
	Host           string `json:"host"`
	Container      string `json:"container"`
	Stream         string `json:"stream"`
	Error          bool   `json:"error"`
	Text           string `json:"text"`
	TextBase64     string `json:"text_base64"`
	ContainerID    string `json:"container_id"`
	Image          string `json:"image"`
	ComposeProject string `json:"compose_project"`
	ComposeService string `json:"compose_service"`
}

type linesResp struct {
	Lines []jsonLine `json:"lines"`
	Next  *string    `json:"next"`
}

func getLines(t *testing.T, h http.Handler, target string) linesResp {
	t.Helper()
	rec := get(t, h, target)
	if rec.Code != 200 {
		t.Fatalf("%s: status %d, body %s", target, rec.Code, rec.Body)
	}
	var r linesResp
	if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestContainers(t *testing.T) {
	h := handle(newStore(t), nil, &safeBuf{})
	rec := get(t, h, "/api/containers")
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"containers":[]}` {
		t.Errorf("empty = %d %q", rec.Code, rec.Body)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("content type = %q", ct)
	}
	h = handle(newStore(t,
		mk("a", "web", 0, "x"), mk("a", "web", 1, "y"), mk("b", "web", 2, "z"), mk("a", "db", 3, "w")), nil, &safeBuf{})
	rec = get(t, h, "/api/containers")
	want := `{"containers":[{"host":"a","container":"db"},{"host":"a","container":"web"},{"host":"b","container":"web"}]}`
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != want {
		t.Errorf("all = %d %q", rec.Code, rec.Body)
	}
	rec = get(t, h, "/api/containers?host=b")
	want = `{"containers":[{"host":"b","container":"web"}]}`
	if strings.TrimSpace(rec.Body.String()) != want {
		t.Errorf("host b = %q", rec.Body)
	}
}

func TestLinesFields(t *testing.T) {
	l := logline.Line{Time: base.Add(1), Host: "vps-1", Container: "web", Stream: logstream.Stderr, Text: "hi",
		ContainerID: "abc", Image: "myapp:1.4", ComposeProject: "shop", ComposeService: "web"}
	whole := mk("vps-1", "web", time.Hour, "whole")
	h := handle(newStore(t, l, whole), nil, &safeBuf{})
	rec := get(t, h, "/api/lines?container=web")
	want := `{"lines":[{"cursor":"1796565600000000001.1","time":"2026-12-06T14:00:00.000000001Z","host":"vps-1","container":"web","stream":"stderr","error":false,"text":"hi",` +
		`"container_id":"abc","image":"myapp:1.4","compose_project":"shop","compose_service":"web"},` +
		`{"cursor":"1796569200000000000.2","time":"2026-12-06T15:00:00.000000000Z","host":"vps-1","container":"web","stream":"stdout","error":false,"text":"whole",` +
		`"container_id":"","image":"","compose_project":"","compose_service":""}],"next":null,"position":"` + h.tail.Position().String() + `"}`
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != want {
		t.Errorf("got %d %s\nwant %s", rec.Code, rec.Body, want)
	}
	for k, v := range map[string]string{"X-Content-Type-Options": "nosniff", "Cache-Control": "no-store", "Content-Type": "application/json"} {
		if rec.Header().Get(k) != v {
			t.Errorf("%s = %q", k, rec.Header().Get(k))
		}
	}
}

func TestLinesPages(t *testing.T) {
	for _, n := range []int{25, 20} {
		var lines []logline.Line
		for i := 0; i < n; i++ {
			lines = append(lines, mk("a", "web", time.Duration(i/3)*time.Second, fmt.Sprint(i)))
		}
		h := handle(newStore(t, lines...), nil, &safeBuf{})
		var sizes []int
		seen := map[string]bool{}
		target := "/api/lines?container=web&limit=10"
		for page := 0; page < 10; page++ {
			r := getLines(t, h, target)
			sizes = append(sizes, len(r.Lines))
			for _, l := range r.Lines {
				if seen[l.Text] {
					t.Errorf("n=%d: line %s twice", n, l.Text)
				}
				seen[l.Text] = true
			}
			if r.Next == nil {
				break
			}
			target = "/api/lines?container=web&limit=10&cursor=" + *r.Next
		}
		if len(seen) != n {
			t.Errorf("n=%d: saw %d lines", n, len(seen))
		}
		want := fmt.Sprint([]int{10, 10, 5})
		if n == 20 {
			want = fmt.Sprint([]int{10, 10, 0})
		}
		if fmt.Sprint(sizes) != want {
			t.Errorf("n=%d: pages %v, want %s", n, sizes, want)
		}
	}
}

func TestLinesBounds(t *testing.T) {
	h := handle(newStore(t, mk("a", "web", 0, "0"), mk("a", "web", time.Hour, "1"), mk("a", "web", 2*time.Hour, "2")), nil, &safeBuf{})
	texts := func(q string) string {
		r := getLines(t, h, "/api/lines?container=web"+q)
		var s []string
		for _, l := range r.Lines {
			s = append(s, l.Text)
		}
		return strings.Join(s, ",")
	}
	cases := []struct{ q, want string }{
		{"", "0,1,2"},
		{"&start=2026-12-06T15:00:00Z", "1,2"},
		{"&end=2026-12-06T15:00:00Z", "0"},
		{"&start=2026-12-06T14:00:00Z&end=2026-12-06T16:00:00Z", "0,1"},
		{"&start=&end=", "0,1,2"},
		{"&start=2026-12-06T16:00:00Z&end=2026-12-06T15:00:00Z", ""},
		{"&start=2026-12-06T17:00:00%2B02:00&end=2026-12-06T18:00:00%2B02:00", "1"},
		{"&start=2026-12-06T15:00:00.000000000Z", "1,2"},
	}
	for _, c := range cases {
		if got := texts(c.q); got != c.want {
			t.Errorf("%q: got %q, want %q", c.q, got, c.want)
		}
	}
	rec := get(t, h, "/api/lines?container=web&start=2026-12-06T17:00:00+02:00")
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "%2B") {
		t.Errorf("unencoded plus = %d %s", rec.Code, rec.Body)
	}
}

func TestLinesInvalidUTF8(t *testing.T) {
	texts := []string{"\xff\xfe raw", "ok", "has � in it", "tab\tctl\x01", "<script>alert(1)</script>", ""}
	var lines []logline.Line
	for i, s := range texts {
		lines = append(lines, mk("a", "web", time.Duration(i), s))
	}
	h := handle(newStore(t, lines...), nil, &safeBuf{})
	r := getLines(t, h, "/api/lines?container=web")
	if len(r.Lines) != len(texts) {
		t.Fatalf("got %d lines", len(r.Lines))
	}
	if r.Lines[0].Text != "�� raw" || r.Lines[0].TextBase64 != "//4gcmF3" {
		t.Errorf("bad line = %+v", r.Lines[0])
	}
	for i := 1; i < len(texts); i++ {
		if r.Lines[i].Text != texts[i] || r.Lines[i].TextBase64 != "" {
			t.Errorf("line %d = %+v", i, r.Lines[i])
		}
	}
	rec := get(t, h, "/api/lines?container=web&limit=1")
	if strings.Contains(rec.Body.String(), "text_base64") != true {
		t.Errorf("body lacks text_base64: %s", rec.Body)
	}
	rec = get(t, h, "/api/lines?container=web&start=2026-12-06T14:00:00.000000001Z&limit=1")
	if strings.Contains(rec.Body.String(), "text_base64") {
		t.Errorf("valid line has text_base64: %s", rec.Body)
	}
}

func TestLinesBadRequest(t *testing.T) {
	h := handle(newStore(t, mk("a", "web", 0, "x")), nil, &safeBuf{})
	for _, q := range []string{
		"", "?container=", "?host=a", "?container=web&start=yesterday", "?container=web&end=1",
		"?container=web&limit=0", "?container=web&limit=-1", "?container=web&limit=1001", "?container=web&limit=x",
		"?container=web&cursor=x", "?container=web&cursor=1", "?container=web&cursor=1.0", "?container=web&cursor=1.2.3",
		"?container=web&cursor=1.-2", "?container=web&cursor=a.1", "?container=web&cursor=1.2x",
		"?container=%zz",
		"?container=web&order=desc", "?container=web&order=NEWEST", "?container=web&order=x", "?container=web&order=1",
		"?text=", "?host=a&text=", "?text=x&order=oldest", "?container=web&text=x&order=oldest",
	} {
		rec := get(t, h, "/api/lines"+q)
		var e struct{ Error string }
		if err := json.Unmarshal(rec.Body.Bytes(), &e); rec.Code != 400 || err != nil || e.Error == "" ||
			rec.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%q: %d %s", q, rec.Code, rec.Body)
		}
		if strings.Contains(q, "order=") && !strings.Contains(e.Error, "order") {
			t.Errorf("%q: error %q does not name order", q, e.Error)
		}
	}
}

func TestLinesNewestPages(t *testing.T) {
	var ls []logline.Line
	for i := 1; i <= 5; i++ {
		ls = append(ls, mk("a", "web", time.Duration(i)*time.Second, fmt.Sprint(i)))
	}
	h := handle(newStore(t, ls...), nil, &safeBuf{})
	target := "/api/lines?container=web&order=newest&limit=2"
	var got [][]string
	var nexts []*string
	for i := 0; i < 5; i++ {
		r := getLines(t, h, target)
		var tx []string
		for _, l := range r.Lines {
			tx = append(tx, l.Text)
		}
		got = append(got, tx)
		nexts = append(nexts, r.Next)
		if r.Next == nil {
			break
		}
		target = "/api/lines?container=web&order=newest&limit=2&cursor=" + *r.Next
	}
	want := [][]string{{"5", "4"}, {"3", "2"}, {"1"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pages = %v, want %v", got, want)
	}
	if nexts[0] == nil || nexts[1] == nil || nexts[2] != nil {
		t.Errorf("nexts = %v", nexts)
	}

	// Seven lines in groups of three sharing a time, on two hosts.
	var gs []logline.Line
	for i := 0; i < 7; i++ {
		host := "a"
		if i%2 == 1 {
			host = "b"
		}
		gs = append(gs, mk(host, "web", time.Duration(i/3)*time.Second, fmt.Sprint(i)))
	}
	h = handle(newStore(t, gs...), nil, &safeBuf{})
	target = "/api/lines?container=web&order=newest&limit=2"
	var all []string
	for i := 0; i < 10; i++ {
		r := getLines(t, h, target)
		for _, l := range r.Lines {
			all = append(all, l.Text)
		}
		if r.Next == nil {
			break
		}
		target = "/api/lines?container=web&order=newest&limit=2&cursor=" + *r.Next
	}
	if want := []string{"6", "5", "4", "3", "2", "1", "0"}; !reflect.DeepEqual(all, want) {
		t.Errorf("groups = %v, want %v", all, want)
	}
}

// Lines so long that a page ends before its limit: next still leads to the rest.
func TestLinesLong(t *testing.T) {
	var ls []logline.Line
	for i := range 10 {
		ls = append(ls, mk("a", "web", time.Duration(i), fmt.Sprint(i)+strings.Repeat("x", 1<<20)))
	}
	h := handle(newStore(t, ls...), nil, &safeBuf{})
	for order, want := range map[string]string{"oldest": "0123456789", "newest": "9876543210"} {
		target := "/api/lines?container=web&limit=1000&order=" + order
		got, next := "", ""
		for range 10 {
			r := getLines(t, h, target+next)
			if len(r.Lines) > store.PageBytes>>20 {
				t.Errorf("%s: %d MiB in one page", order, len(r.Lines))
			}
			for _, l := range r.Lines {
				got += l.Text[:1]
			}
			if r.Next == nil {
				break
			}
			next = "&cursor=" + *r.Next
		}
		if got != want {
			t.Errorf("%s: lines %s, want %s", order, got, want)
		}
	}
}

func TestLinesOrderDefault(t *testing.T) {
	l := logline.Line{Time: base.Add(1), Host: "vps-1", Container: "web", Stream: logstream.Stderr, Text: "hi",
		ContainerID: "abc", Image: "myapp:1.4", ComposeProject: "shop", ComposeService: "web"}
	h := handle(newStore(t, l, mk("vps-1", "web", time.Hour, "whole")), nil, &safeBuf{})
	a := get(t, h, "/api/lines?container=web").Body.String()
	for _, q := range []string{"&order=oldest", "&order="} {
		if b := get(t, h, "/api/lines?container=web"+q).Body.String(); a != b {
			t.Errorf("%q: %q != %q", q, b, a)
		}
	}
}

func TestLinesNone(t *testing.T) {
	h := handle(newStore(t, mk("a", "web", 0, "x")), nil, &safeBuf{})
	for _, q := range []string{"?container=nothere", "?container=web&start=2030-01-01T00:00:00Z"} {
		rec := get(t, h, "/api/lines"+q)
		if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"lines":[],"next":null,"position":"`+h.tail.Position().String()+`"}` {
			t.Errorf("%q: %d %s", q, rec.Code, rec.Body)
		}
	}
}

func TestOwnPageOnly(t *testing.T) {
	h := handle(newStore(t, mk("a", "web", 0, "x")), nil, &safeBuf{})
	refused := [][]string{
		{"Host", "evil.example"},
		{"Host", "evil.example:7071"},
		{"Sec-Fetch-Site", "cross-site"},
		{"Sec-Fetch-Site", "same-site"},
		{"Origin", "http://127.0.0.1:9999"},
		{"Origin", "http://evil.example"},
	}
	for _, hdr := range refused {
		for _, p := range []string{"/api/containers", "/api/lines?container=web"} {
			rec := get(t, h, p, hdr...)
			if rec.Code != 403 {
				t.Errorf("%v %s: %d", hdr, p, rec.Code)
			}
			for k := range rec.Header() {
				if strings.HasPrefix(k, "Access-Control-") {
					t.Errorf("%v: header %s", hdr, k)
				}
			}
		}
	}
	allowed := [][]string{
		nil,
		{"Sec-Fetch-Site", "same-origin"},
		{"Sec-Fetch-Site", "none"},
		{"Host", "localhost:9000"},
		{"Host", "localhost"},
		{"Host", "[::1]:7071"},
		{"Origin", "http://127.0.0.1:7071"},
	}
	for _, hdr := range allowed {
		rec := get(t, h, "/api/containers", hdr...)
		if rec.Code != 200 {
			t.Errorf("%v: %d", hdr, rec.Code)
		}
		for k := range rec.Header() {
			if strings.HasPrefix(k, "Access-Control-") {
				t.Errorf("%v: header %s", hdr, k)
			}
		}
	}
}

type failing struct{}

func (failing) Containers(context.Context, string) ([]store.Container, error) {
	return nil, errors.New("store /secret/path.db: boom")
}

func (failing) Between(context.Context, string, string, time.Time, time.Time, store.Cursor, int) ([]logline.Line, store.Cursor, error) {
	return nil, store.Cursor{}, errors.New("store /secret/path.db: boom")
}

func (failing) BetweenNewest(context.Context, string, string, time.Time, time.Time, store.Cursor, int) ([]logline.Line, store.Cursor, error) {
	return nil, store.Cursor{}, errors.New("store /secret/path.db: boom")
}

func (failing) Search(context.Context, string, string, string, time.Time, time.Time, store.Cursor, int) ([]logline.Line, store.Cursor, bool, error) {
	return nil, store.Cursor{}, false, errors.New("store /secret/path.db: boom")
}

func (failing) Errors(context.Context, string, string, string, time.Time, time.Time, store.Cursor, int, bool) ([]logline.Line, store.Cursor, bool, error) {
	return nil, store.Cursor{}, false, errors.New("store /secret/path.db: boom")
}

func (failing) ErrorsSince(context.Context, string, time.Time) ([]store.ContainerErrors, error) {
	return nil, errors.New("store /secret/path.db: boom")
}

func TestStoreError(t *testing.T) {
	var errb safeBuf
	h := handle(failing{}, nil, &errb)
	for _, p := range []string{"/api/containers", "/api/lines?container=web", "/api/lines?container=web&order=newest", "/api/lines?text=" + searchMark,
		"/api/containers?errors_since=2026-12-06T14:00:00Z", "/api/lines?container=web&errors=only"} {
		rec := get(t, h, p)
		if rec.Code != 500 || strings.Contains(rec.Body.String(), "secret") || strings.Contains(rec.Body.String(), searchMark) || !strings.Contains(rec.Body.String(), "internal error") {
			t.Errorf("%s: %d %s", p, rec.Code, rec.Body)
		}
	}
	s := errb.String()
	if strings.Count(s, "\n") != 6 || !strings.HasPrefix(s, "hub: ") || strings.Contains(s, searchMark) {
		t.Errorf("errOut = %q", s)
	}
}

func TestMethodsAndPaths(t *testing.T) {
	h := handle(newStore(t), nil, &safeBuf{})
	req := httptest.NewRequest("POST", "http://127.0.0.1:7071/api/containers", nil)
	req.Host = "127.0.0.1:7071"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 405 || rec.Header().Get("Allow") == "" || !json.Valid(rec.Body.Bytes()) {
		t.Errorf("POST: %d %v %s", rec.Code, rec.Header(), rec.Body)
	}
	rec = get(t, h, "/nope")
	var e struct{ Error string }
	if err := json.Unmarshal(rec.Body.Bytes(), &e); rec.Code != 404 || err != nil || e.Error == "" {
		t.Errorf("/nope: %d %s", rec.Code, rec.Body)
	}
}

// ---- the page's files (ADR 0031) ----

func pageHandler(t *testing.T) http.Handler {
	t.Helper()
	return handle(newStore(t, mk("a", "web", 0, "x")), nil, &safeBuf{})
}

func TestPage(t *testing.T) {
	h := pageHandler(t)
	index := get(t, h, "/")
	if index.Code != 200 || !strings.Contains(index.Body.String(), `<div id="root">`) {
		t.Fatalf("/: %d %s", index.Code, index.Body)
	}
	// Every file the page names must be there.
	refs := regexp.MustCompile(`(?:src|href)="([^"]+)"`).FindAllStringSubmatch(index.Body.String(), -1)
	if len(refs) < 3 {
		t.Errorf("index.html names only %d files: %v", len(refs), refs)
	}
	for _, r := range refs {
		if rec := get(t, h, r[1]); rec.Code != 200 || rec.Body.Len() == 0 {
			t.Errorf("%s: %d, %d bytes", r[1], rec.Code, rec.Body.Len())
		}
	}
	// And every font and other file the styles name.
	css := get(t, h, "/assets/app.css").Body.String()
	urls := regexp.MustCompile(`url\(([^)]+)\)`).FindAllStringSubmatch(css, -1)
	if len(urls) < 3 {
		t.Errorf("app.css names only %d files: %v", len(urls), urls)
	}
	for _, u := range urls {
		if rec := get(t, h, strings.Trim(u[1], `"'`)); rec.Code != 200 || rec.Body.Len() == 0 {
			t.Errorf("%s: %d, %d bytes", u[1], rec.Code, rec.Body.Len())
		}
	}
	for p, want := range map[string]string{
		"/":                                  "text/html; charset=utf-8",
		"/index.html":                        "text/html; charset=utf-8",
		"/assets/app.js":                     "text/javascript; charset=utf-8",
		"/assets/app.css":                    "text/css; charset=utf-8",
		"/assets/favicon.svg":                "image/svg+xml",
		"/assets/OpenMono-Regular.woff2":     "font/woff2",
		"/assets/OpenMono-Medium.woff2":      "font/woff2",
		"/assets/OpenMonoKinky-Medium.woff2": "font/woff2",
		"/assets/OFL.txt":                    "text/plain; charset=utf-8",
	} {
		if rec := get(t, h, p); rec.Code != 200 || rec.Header().Get("Content-Type") != want {
			t.Errorf("%s: %d, type %q, want %q", p, rec.Code, rec.Header().Get("Content-Type"), want)
		}
	}
}

// Every compiled file needs a known type: with nosniff, a browser refuses a
// script or style sheet of the wrong one.
func TestPageTypesKnown(t *testing.T) {
	err := fs.WalkDir(web.Files(), ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && contentTypes[path.Ext(name)] == "" {
			t.Errorf("%s: no content type for %q", name, path.Ext(name))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPageNotFound(t *testing.T) {
	h := pageHandler(t)
	for _, p := range []string{"/assets", "/assets/", "/assets/nope.js", "/nope", "/../go.mod", "/assets/../../embed.go", "/dist/index.html", "//", "/index.html/", "/api", "/api/", "/api/index.html"} {
		rec := get(t, h, p)
		var e struct{ Error string }
		if err := json.Unmarshal(rec.Body.Bytes(), &e); rec.Code != 404 || err != nil || e.Error != "not found" {
			t.Errorf("%s: %d %s", p, rec.Code, rec.Body)
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
			t.Errorf("%s: type %q", p, ct)
		}
	}
}

func TestPageHeaders(t *testing.T) {
	h := pageHandler(t)
	want := map[string]string{
		"Content-Security-Policy": "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; font-src 'self'; " +
			"connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
		"X-Content-Type-Options": "nosniff",
		"Referrer-Policy":        "no-referrer",
		"Cache-Control":          "no-cache",
	}
	for _, p := range []string{"/", "/assets/app.js", "/assets/app.css", "/assets/OpenMono-Regular.woff2"} {
		rec := get(t, h, p)
		for k, v := range want {
			if got := rec.Header().Get(k); got != v {
				t.Errorf("%s: %s = %q, want %q", p, k, got, v)
			}
		}
		for k := range rec.Header() {
			if strings.HasPrefix(k, "Access-Control-") {
				t.Errorf("%s: header %s", p, k)
			}
		}
	}
	// API replies keep their own headers: log data is never kept by a cache.
	rec := get(t, h, "/api/containers")
	if cc, tag := rec.Header().Get("Cache-Control"), rec.Header().Get("ETag"); cc != "no-store" || tag != "" {
		t.Errorf("API: Cache-Control %q, ETag %q", cc, tag)
	}
}

func TestPageETag(t *testing.T) {
	h := pageHandler(t)
	seen := map[string]string{}
	for _, p := range []string{"/", "/assets/app.js", "/assets/OpenMono-Regular.woff2", "/assets/OpenMono-Medium.woff2"} {
		tag := get(t, h, p).Header().Get("ETag")
		if len(tag) < 10 || tag[0] != '"' {
			t.Fatalf("%s: ETag %q", p, tag)
		}
		if other, ok := seen[tag]; ok {
			t.Errorf("%s and %s share the ETag %s", p, other, tag)
		}
		seen[tag] = p
		if rec := get(t, h, p, "If-None-Match", tag); rec.Code != 304 || rec.Body.Len() != 0 {
			t.Errorf("%s with its ETag: %d, %d bytes", p, rec.Code, rec.Body.Len())
		}
		if rec := get(t, h, p, "If-None-Match", `"another"`); rec.Code != 200 || rec.Body.Len() == 0 {
			t.Errorf("%s with another ETag: %d, %d bytes", p, rec.Code, rec.Body.Len())
		}
	}
}

func TestPageHost(t *testing.T) {
	h := pageHandler(t)
	files := []string{"/", "/assets/app.js", "/assets/app.css", "/assets/OpenMono-Regular.woff2"}
	for _, p := range files {
		for _, host := range []string{"evil.example", "evil.example:7071", "192.168.1.2:7071", ""} {
			if rec := get(t, h, p, "Host", host); rec.Code != 403 || !json.Valid(rec.Body.Bytes()) {
				t.Errorf("Host %q %s: %d", host, p, rec.Code)
			}
		}
		for _, host := range []string{"localhost:9000", "localhost", "[::1]:7071", "127.0.0.1"} {
			if rec := get(t, h, p, "Host", host); rec.Code != 200 {
				t.Errorf("Host %q %s: %d", host, p, rec.Code)
			}
		}
		// Following a link from another site must open the page.
		if rec := get(t, h, p, "Sec-Fetch-Site", "cross-site"); rec.Code != 200 {
			t.Errorf("cross-site %s: %d", p, rec.Code)
		}
	}
	// The data, and any path that is not a file, keep the cross-site check.
	for _, p := range []string{"/api/containers", "/api/lines?container=web", "/nope"} {
		if rec := get(t, h, p, "Sec-Fetch-Site", "cross-site"); rec.Code != 403 {
			t.Errorf("cross-site %s: %d", p, rec.Code)
		}
	}
}

func TestPageMethods(t *testing.T) {
	h := pageHandler(t)
	for method, want := range map[string]int{"HEAD": 200, "POST": 405, "DELETE": 405, "OPTIONS": 405} {
		for _, p := range []string{"/", "/assets/app.js"} {
			req := httptest.NewRequest(method, "http://127.0.0.1:7071"+p, nil)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != want {
				t.Errorf("%s %s: %d, want %d", method, p, rec.Code, want)
			}
			if want == 405 && rec.Header().Get("Allow") != "GET, HEAD" {
				t.Errorf("%s %s: Allow %q", method, p, rec.Header().Get("Allow"))
			}
			if want == 200 && (rec.Body.Len() != 0 || rec.Header().Get("Content-Length") == "") {
				t.Errorf("%s %s: %d bytes, length %q", method, p, rec.Body.Len(), rec.Header().Get("Content-Length"))
			}
		}
	}
}

// ---- Search (ADR 0077) ----

// searchMark is a searched text that must show up in no error and no log line.
const searchMark = "SEARCHMARK"

// textsOf gives each line as "host/container text".
func textsOf(ls []jsonLine) []string {
	var out []string
	for _, l := range ls {
		out = append(out, l.Host+"/"+l.Container+" "+l.Text)
	}
	return out
}

func TestLinesSearch(t *testing.T) {
	st := newStore(t,
		mk("a", "web", 1, "Timeout one"), mk("b", "web", 2, "timeout two"), mk("a", "db", 3, "TIMEOUT three"),
		mk("b", "cache", 4, "all fine"), mk("a", "web", 5, "100% done"), mk("a", "web", 6, "100 done"),
		mk("a", "web", 7, "a_b"), mk("a", "web", 8, "axb"))
	var errb safeBuf
	h := handle(st, nil, &errb)
	all := []string{"a/db TIMEOUT three", "b/web timeout two", "a/web Timeout one"}
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"container=web&text=timeout", []string{"b/web timeout two", "a/web Timeout one"}},
		{"container=web&host=a&text=timeout", []string{"a/web Timeout one"}},
		{"text=timeout", all},
		{"host=a&text=timeout", []string{"a/db TIMEOUT three", "a/web Timeout one"}},
		{"text=timeout&order=newest", all},
		{"text=timeout&order=", all},
		{"container=nothere&text=timeout", nil},
		{"text=%25", []string{"a/web 100% done"}},
		{"text=_", []string{"a/web a_b"}},
		{"text=+done", []string{"a/web 100 done", "a/web 100% done"}},
		{"text=timeout&start=2026-12-06T14:00:00.000000002Z&end=2026-12-06T14:00:00.000000003Z", []string{"b/web timeout two"}},
	} {
		r := getLines(t, h, "/api/lines?"+tc.query)
		if got := textsOf(r.Lines); !reflect.DeepEqual(got, tc.want) || r.Next != nil {
			t.Errorf("%s: %v, next %v; want %v", tc.query, got, r.Next, tc.want)
		}
	}

	rec := get(t, h, "/api/lines?text=nowhere")
	if want := `{"lines":[],"next":null,"position":"` + h.tail.Position().String() + `"}`; rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != want {
		t.Errorf("no match: %d %s", rec.Code, rec.Body)
	}

	var got []string
	target := "/api/lines?text=timeout&limit=1"
	for i := 0; ; i++ {
		if i > 5 {
			t.Fatal("too many pages")
		}
		r := getLines(t, h, target)
		got = append(got, textsOf(r.Lines)...)
		if r.Next == nil {
			break
		}
		target = "/api/lines?text=timeout&limit=1&cursor=" + *r.Next
	}
	if !reflect.DeepEqual(got, all) {
		t.Errorf("pages = %v, want %v", got, all)
	}

	// No refusal repeats the searched text, and none of them is logged.
	for _, q := range []string{
		"&start=x", "&end=x", "&limit=0", "&cursor=x", "&order=oldest", "&order=x", "&x=%zz",
	} {
		rec := get(t, h, "/api/lines?text="+searchMark+q)
		if rec.Code != 400 || strings.Contains(rec.Body.String(), searchMark) {
			t.Errorf("%s: %d %s", q, rec.Code, rec.Body)
		}
	}
	for _, hdr := range [][]string{{"Host", "evil.example"}, {"Sec-Fetch-Site", "cross-site"}} {
		if rec := get(t, h, "/api/lines?text="+searchMark, hdr...); rec.Code != 403 || strings.Contains(rec.Body.String(), searchMark) {
			t.Errorf("%v: %d %s", hdr, rec.Code, rec.Body)
		}
	}
	if s := errb.String(); s != "" {
		t.Errorf("errOut = %q", s)
	}
}

// more says it found nothing yet, but that there may be more.
type more struct{ failing }

func (more) Search(context.Context, string, string, string, time.Time, time.Time, store.Cursor, int) ([]logline.Line, store.Cursor, bool, error) {
	return nil, store.Cursor{TS: 123, ID: 4}, true, nil
}

func TestLinesSearchEmptyPage(t *testing.T) {
	h := handle(more{}, nil, &safeBuf{})
	rec := get(t, h, "/api/lines?text=x")
	want := `{"lines":[],"next":"123.4","position":"` + h.tail.Position().String() + `"}`
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != want {
		t.Errorf("%d %s, want %s", rec.Code, rec.Body, want)
	}
}

// someUnknown has one count, and one that is not known yet.
type someUnknown struct{ failing }

func (someUnknown) ErrorsSince(context.Context, string, time.Time) ([]store.ContainerErrors, error) {
	return []store.ContainerErrors{
		{Container: store.Container{Host: "a", Name: "db"}},
		{Container: store.Container{Host: "a", Name: "web"}, Errors: 3, Known: true},
	}, nil
}

func TestContainersErrors(t *testing.T) {
	const since = "/api/containers?errors_since=2026-12-06T14:00:00Z"
	want := func(h http.Handler, target string, code int, body string) {
		t.Helper()
		if rec := get(t, h, target); rec.Code != code || strings.TrimSpace(rec.Body.String()) != body {
			t.Errorf("%s: %d %s, want %d %s", target, rec.Code, rec.Body, code, body)
		}
	}
	h := handle(newStore(t), nil, &safeBuf{})
	want(h, since, 200, `{"containers":[]}`)

	st := newStore(t,
		mk("a", "web", -1, "ERROR before"), mk("a", "web", 0, "ERROR at"), mk("a", "web", time.Hour, "ERROR after"),
		mk("a", "web", time.Hour, "fine"), mk("a", "db", 1, "fine"), mk("b", "web", 1, "fine"))
	h = handle(st, nil, &safeBuf{})
	counted := `{"containers":[{"host":"a","container":"db","errors":0},{"host":"a","container":"web","errors":2},{"host":"b","container":"web","errors":0}]}`
	want(h, since, 200, counted)
	if err := st.CountErrors(context.Background()); err != nil {
		t.Fatal(err)
	}
	want(h, since, 200, counted)
	want(h, since+"&host=b", 200, `{"containers":[{"host":"b","container":"web","errors":0}]}`)
	plain := `{"containers":[{"host":"a","container":"db"},{"host":"a","container":"web"},{"host":"b","container":"web"}]}`
	want(h, "/api/containers", 200, plain)
	want(h, "/api/containers?errors_since=", 200, plain)
	want(h, "/api/containers?errors_since=yesterday", 400,
		`{"error":"errors_since: \"yesterday\" is not an RFC 3339 time; write a + in an offset as %2B, or use Z"}`)

	want(handle(someUnknown{}, nil, &safeBuf{}), since, 200,
		`{"containers":[{"host":"a","container":"db","errors":null},{"host":"a","container":"web","errors":3}]}`)
}

// An error sent through the tail shows in the next answer, with no live stream
// open. The lines are of now, so that the records count them.
func TestContainersErrorsNewLine(t *testing.T) {
	now := time.Now().UTC()
	line := func(c, text string) logline.Line {
		return logline.Line{Time: now, Host: "a", Container: c, Stream: logstream.Stdout, Text: text}
	}
	st := newStore(t, line("web", "fine"))
	h := handle(st, nil, &safeBuf{})
	if err := st.CountErrors(context.Background()); err != nil {
		t.Fatal(err)
	}
	target := "/api/containers?errors_since=" + now.Add(-time.Hour).Format(time.RFC3339Nano)
	want := func(body string) {
		t.Helper()
		if rec := get(t, h, target); strings.TrimSpace(rec.Body.String()) != body {
			t.Errorf("%d %s, want %s", rec.Code, rec.Body, body)
		}
	}
	want(`{"containers":[{"host":"a","container":"web","errors":0}]}`)
	tell(t, h, line("web", "ERROR one"))
	want(`{"containers":[{"host":"a","container":"web","errors":1}]}`)
	tell(t, h, line("new", "ERROR two"))
	want(`{"containers":[{"host":"a","container":"new","errors":1},{"host":"a","container":"web","errors":1}]}`)
}

func TestLinesErrors(t *testing.T) {
	st := newStore(t,
		mk("a", "web", 1, "ERROR one"), mk("a", "web", 2, "fine"), mk("b", "web", 3, `{"level":"error","msg":"two"}`),
		mk("a", "db", 4, "ERROR three timeout"), mk("a", "web", 5, "ERROR four Timeout"), mk("a", "web", 6, "timeout, fine"),
		mk("a", "web", 7, "ERROR five"))
	var errb safeBuf
	h := handle(st, nil, &errb)
	one, two := "a/web ERROR one", `b/web {"level":"error","msg":"two"}`
	three, four, five := "a/db ERROR three timeout", "a/web ERROR four Timeout", "a/web ERROR five"
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"container=web", []string{one, two, four, five}},
		{"container=web&order=oldest", []string{one, two, four, five}},
		{"container=web&order=newest", []string{five, four, two, one}},
		{"container=web&host=a", []string{one, four, five}},
		{"container=web&start=2026-12-06T14:00:00.000000003Z&end=2026-12-06T14:00:00.000000007Z", []string{two, four}},
		{"container=nothere", nil},
		{"text=timeout", []string{four, three}},
		{"text=timeout&order=newest", []string{four, three}},
		{"text=timeout&container=web", []string{four}},
	} {
		// All at once, then a line at a time.
		r := getLines(t, h, "/api/lines?errors=only&"+tc.query)
		if got := textsOf(r.Lines); !reflect.DeepEqual(got, tc.want) || r.Next != nil {
			t.Errorf("%s: %v, next %v; want %v", tc.query, got, r.Next, tc.want)
		}
		var got []string
		target := "/api/lines?errors=only&limit=1&" + tc.query
		for i := 0; ; i++ {
			if i > 10 {
				t.Fatalf("%s: too many pages", tc.query)
			}
			r := getLines(t, h, target)
			for _, l := range r.Lines {
				if !l.Error {
					t.Errorf("%s: %q is not marked as an error", tc.query, l.Text)
				}
			}
			got = append(got, textsOf(r.Lines)...)
			if r.Next == nil {
				break
			}
			target = "/api/lines?errors=only&limit=1&" + tc.query + "&cursor=" + *r.Next
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: pages = %v, want %v", tc.query, got, tc.want)
		}
	}
	if r := getLines(t, h, "/api/lines?container=web&errors="); len(r.Lines) != 6 {
		t.Errorf("an empty errors gave %d lines", len(r.Lines))
	}

	for q, message := range map[string]string{
		"container=web&errors=1":              "errors must be only, or left out",
		"container=web&errors=ONLY":           "errors must be only, or left out",
		"errors=only":                         "container is required",
		"errors=only&text=x&order=oldest":     "order must be newest, or left out, with text: a search is newest first",
		"errors=only&container=web&order=old": "order must be oldest or newest",
	} {
		rec := get(t, h, "/api/lines?"+q)
		if rec.Code != 400 || strings.TrimSpace(rec.Body.String()) != `{"error":"`+message+`"}` {
			t.Errorf("%s: %d %s", q, rec.Code, rec.Body)
		}
	}

	empty := handle(more{}, nil, &safeBuf{})
	rec := get(t, empty, "/api/lines?container=web&errors=only")
	want := `{"lines":[],"next":"123.4","position":"` + empty.tail.Position().String() + `"}`
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != want {
		t.Errorf("an empty page: %d %s, want %s", rec.Code, rec.Body, want)
	}
	if s := errb.String(); s != "" {
		t.Errorf("errOut = %q", s)
	}
}

func (more) Errors(context.Context, string, string, string, time.Time, time.Time, store.Cursor, int, bool) ([]logline.Line, store.Cursor, bool, error) {
	return nil, store.Cursor{TS: 123, ID: 4}, true, nil
}
