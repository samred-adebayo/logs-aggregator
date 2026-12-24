package webapi

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/live"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
	"github.com/samred-adebayo/logs-aggregator/internal/store"
	"github.com/samred-adebayo/logs-aggregator/internal/webauth"
)

type liveEvent struct {
	name     string
	raw      string
	Position string     `json:"position"`
	Reason   string     `json:"reason"`
	Lines    []jsonLine `json:"lines"`
}

func (e liveEvent) texts() string {
	var out []string
	for _, l := range e.Lines {
		out = append(out, l.Text)
	}
	return strings.Join(out, " ")
}

// tab is a browser's tab that follows.
type tab struct {
	t      *testing.T
	resp   *http.Response
	events chan liveEvent // closed when the stream ends
	close  func()
}

func openTab(t *testing.T, srv *httptest.Server, query string, hdr ...string) *tab {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL+"/api/live?"+query, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	tb := &tab{t: t, resp: resp, events: make(chan liveEvent, 100), close: cancel}
	go func() {
		defer close(tb.events)
		defer resp.Body.Close()
		in := bufio.NewReader(resp.Body)
		var e liveEvent
		for {
			s, err := in.ReadString('\n')
			if err != nil {
				return
			}
			s = strings.TrimSuffix(s, "\n")
			if name, ok := strings.CutPrefix(s, "event: "); ok {
				e.name = name
			} else if data, ok := strings.CutPrefix(s, "data: "); ok {
				e.raw = data
				if err := json.Unmarshal([]byte(data), &e); err != nil {
					t.Errorf("event %s: %v", data, err)
				}
			} else if s != "" {
				t.Errorf("not part of an event: %q", s)
			} else {
				tb.events <- e
				e = liveEvent{}
			}
		}
	}()
	return tb
}

func (tb *tab) next() liveEvent {
	tb.t.Helper()
	select {
	case e, ok := <-tb.events:
		if !ok {
			tb.t.Fatal("the stream ended")
		}
		return e
	case <-time.After(5 * time.Second):
		tb.t.Fatal("no event")
	}
	return liveEvent{}
}

func (tb *tab) want(name, texts string) liveEvent {
	tb.t.Helper()
	e := tb.next()
	if e.name != name || e.texts() != texts {
		tb.t.Fatalf("got %s %q, want %s %q", e.name, e.texts(), name, texts)
	}
	return e
}

func (tb *tab) ends(within time.Duration) {
	tb.t.Helper()
	limit := time.After(within)
	for {
		select {
		case _, ok := <-tb.events:
			if !ok {
				return
			}
		case <-limit:
			tb.t.Fatalf("still open after %v", within)
		}
	}
}

func tell(t *testing.T, h *handler, ls ...logline.Line) {
	t.Helper()
	for _, l := range ls {
		if err := h.tail.Send(l); err != nil {
			t.Fatal(err)
		}
	}
}

func serve(t *testing.T, h *handler) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.Config.WriteTimeout = 30 * time.Second
	srv.Start()
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	return srv
}

func TestLiveTwoTabs(t *testing.T) {
	h := handle(newStore(t), nil, &safeBuf{})
	srv := serve(t, h)
	one, two, other := openTab(t, srv, "container=web"), openTab(t, srv, "container=web&host=a"), openTab(t, srv, "container=db")
	for k, v := range map[string]string{"Content-Type": "text/event-stream", "Cache-Control": "no-store, no-transform", "X-Accel-Buffering": "no", "X-Content-Type-Options": "nosniff"} {
		if got := one.resp.Header.Get(k); one.resp.StatusCode != 200 || got != v {
			t.Errorf("%d %s = %q", one.resp.StatusCode, k, got)
		}
	}
	for _, tb := range []*tab{one, two, other} {
		tb.want("ready", "")
	}
	began := time.Now()
	tell(t, h, mk("a", "web", 0, "hello"))
	a, b := one.want("lines", "hello"), two.want("lines", "hello")
	if d := time.Since(began); d > time.Second {
		t.Errorf("both had it after %v", d)
	}
	if a.raw != b.raw || a.Position != h.tail.Position().String() {
		t.Errorf("%s and %s", a.raw, b.raw)
	}
	// It reads like the same line from /api/lines.
	if got := getLines(t, h, "/api/lines?container=web"); got.Lines[0] != a.Lines[0] {
		t.Errorf("live %+v, stored %+v", a.Lines[0], got.Lines[0])
	}
	tell(t, h, mk("a", "db", 0, "select"))
	other.want("lines", "select")
}

// Each line says whether it is an error, by the text alone, the same in a page,
// as it arrives and when a tab missed it.
func TestErrorField(t *testing.T) {
	stderr := mk("a", "web", 1, "plain words")
	stderr.Stream = logstream.Stderr
	st := newStore(t)
	h := handle(st, nil, &safeBuf{})
	srv := serve(t, h)
	position := h.tail.Position().String()
	tb := openTab(t, srv, "container=web")
	tb.want("ready", "")
	want := map[string]bool{"plain words": false, `{"level":"error","msg":"x"}`: true, "ERROR \xff": true}
	var live []jsonLine
	for _, l := range []logline.Line{stderr, mk("a", "web", 2, `{"level":"error","msg":"x"}`), mk("a", "web", 3, "ERROR \xff")} {
		tell(t, h, l)
		e := tb.next()
		if e.name != "lines" || len(e.Lines) != 1 || !strings.Contains(e.raw, `"error":`) {
			t.Fatalf("got %s %s", e.name, e.raw)
		}
		live = append(live, e.Lines[0])
	}
	stored := getLines(t, h, "/api/lines?container=web").Lines
	missed := openTab(t, srv, "container=web&after="+position)
	missed.want("ready", "")
	after := missed.next().Lines
	if len(stored) != 3 || len(after) != 3 {
		t.Fatalf("%d stored, %d missed", len(stored), len(after))
	}
	for i, l := range stored {
		text := l.Text
		if l.TextBase64 != "" {
			text = "ERROR \xff"
		}
		if l.Error != want[text] || live[i] != l || after[i] != l {
			t.Errorf("%q: stored %t, live %+v, missed %+v", text, l.Error, live[i], after[i])
		}
	}
}

func TestLiveForgedEvent(t *testing.T) {
	h := handle(newStore(t), nil, &safeBuf{})
	tb := openTab(t, serve(t, h), "container=web")
	tb.want("ready", "")
	for _, evil := range []string{"x\n\nevent: reset\ndata: {}\n\n", "x\r\revent: reset\rdata: {}\r\r", "x\r\n\r\nevent: reset", "a\u2028b\u2029c\x00</script>"} {
		tell(t, h, mk("a", "web", 0, evil))
		if e := tb.want("lines", evil); strings.ContainsAny(e.raw, "\r\n") {
			t.Errorf("a line break in %q", e.raw)
		}
	}
	tell(t, h, mk("a", "web", 0, "\xff raw"))
	if e := tb.want("lines", "\uFFFD raw"); e.Lines[0].TextBase64 != "/yByYXc=" {
		t.Errorf("exact bytes: %s", e.raw)
	}
}

// From a page of stored lines into the stream: nothing is missed between them.
func TestLiveAfterPage(t *testing.T) {
	st := newStore(t, mk("a", "web", 0, "1"))
	h := handle(st, nil, &safeBuf{})
	srv := serve(t, h)
	var page struct{ Position string }
	if err := json.Unmarshal(get(t, h, "/api/lines?container=web").Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	tell(t, h, mk("a", "web", 2, "2"), mk("a", "db", 2, "other"), mk("a", "web", 1, "late"))
	tb := openTab(t, srv, "container=web&after="+page.Position)
	if e := tb.want("ready", ""); e.Position != page.Position {
		t.Errorf("ready at %s, want %s", e.Position, page.Position)
	}
	e := tb.want("lines", "2 late")
	tell(t, h, mk("a", "web", 3, "3"))
	tb.want("lines", "3")
	openTab(t, srv, "container=web&after="+e.Position).want("ready", "")

	// A hub that was started again knows nothing about the positions before.
	h.tail = live.New(st)
	tb = openTab(t, srv, "container=web&after="+page.Position)
	tb.want("ready", "")
	if e := tb.want("reset", ""); e.Reason != "restart" || e.Position != h.tail.Position().String() {
		t.Errorf("reset: %s", e.raw)
	}
	tell(t, h, mk("a", "web", 4, "4"))
	tb.want("lines", "4")
}

// slowRead stores a line between the position and the lines of a page, where a
// wrong order would lose it.
type slowRead struct {
	Reader
	before func()
}

func (s slowRead) BetweenNewest(ctx context.Context, host, container string, start, end time.Time, c store.Cursor, n int) ([]logline.Line, store.Cursor, error) {
	ls, cur, err := s.Reader.BetweenNewest(ctx, host, container, start, end, c, n)
	s.before()
	return ls, cur, err
}

func TestPositionBeforeLines(t *testing.T) {
	st := newStore(t, mk("a", "web", 0, "1"))
	h := handle(st, nil, &safeBuf{})
	h.r = slowRead{st, func() { tell(t, h, mk("a", "web", 1, "2")) }}
	var page struct {
		Position string
		Lines    []jsonLine
	}
	if err := json.Unmarshal(get(t, h, "/api/lines?container=web&order=newest").Body.Bytes(), &page); err != nil || len(page.Lines) != 1 {
		t.Fatalf("%+v, %v", page, err)
	}
	tb := openTab(t, serve(t, h), "container=web&after="+page.Position)
	tb.want("ready", "")
	tb.want("lines", "2")
}

func TestLiveTooMuchMissed(t *testing.T) {
	st := newStore(t)
	h := handle(st, nil, &safeBuf{})
	start := h.tail.Position()
	lines := make([]logline.Line, 5001)
	for i := range lines {
		lines[i] = mk("a", "web", time.Duration(i), "x")
	}
	if err := st.Append(lines...); err != nil {
		t.Fatal(err)
	}
	tell(t, h, mk("a", "web", 0, "last"))
	tb := openTab(t, serve(t, h), "container=web&after="+start.String())
	for {
		if e := tb.next(); e.name == "reset" {
			if e.Reason != "missed" {
				t.Errorf("reason = %q", e.Reason)
			}
			return
		}
	}
}

func TestLiveBadRequest(t *testing.T) {
	h := handle(newStore(t), nil, &safeBuf{})
	for _, q := range []string{"", "container=", "container=web&after=x", "container=web&after=.1"} {
		if rec := get(t, h, "/api/live?"+q); rec.Code != 400 || !strings.HasPrefix(rec.Body.String(), `{"error":`) {
			t.Errorf("%q: %d %s", q, rec.Code, rec.Body)
		}
	}
	if rec := get(t, h, "/api/live?container=web", "Sec-Fetch-Site", "cross-site"); rec.Code != 403 {
		t.Errorf("from another site: %d", rec.Code)
	}
}

func TestLiveBeat(t *testing.T) {
	h := handle(newStore(t), nil, &safeBuf{})
	if h.beatTime != 15*time.Second {
		t.Errorf("beat = %v", h.beatTime)
	}
	h.beatTime = 20 * time.Millisecond
	srv := httptest.NewUnstartedServer(h)
	srv.Config.WriteTimeout = 100 * time.Millisecond
	srv.Start()
	t.Cleanup(func() { srv.CloseClientConnections(); srv.Close() })
	tb := openTab(t, srv, "container=web")
	tb.want("ready", "")
	tell(t, h, mk("a", "db", 0, "not for this tab"))
	// Well past the server's limit for other answers.
	for i := range 20 {
		if e := tb.want("beat", ""); i > 1 && e.Position != h.tail.Position().String() {
			t.Errorf("beat at %s, want %s", e.Position, h.tail.Position())
		}
	}
}

// streams counts the goroutines that serve a stream.
func streams() int {
	buf := make([]byte, 4<<20)
	return strings.Count(string(buf[:runtime.Stack(buf, true)]), "webapi.(*handler).live(")
}

// waitNoStream waits until no goroutine of a stream is left.
func waitNoStream(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if streams() == 0 {
			return
		}
	}
	t.Errorf("%d streams left in the hub", streams())
}

func TestLiveTabCloses(t *testing.T) {
	h := handle(newStore(t), nil, &safeBuf{})
	srv := serve(t, h)
	for range 5 {
		openTab(t, srv, "container=web").want("ready", "")
	}
	if streams() != 5 {
		t.Fatalf("%d streams, want 5", streams())
	}
	http.DefaultClient.CloseIdleConnections()
	srv.CloseClientConnections()
	waitNoStream(t)
}

func TestLiveStuckBrowser(t *testing.T) {
	h := handle(newStore(t), nil, &safeBuf{})
	srv := serve(t, h)
	start := h.tail.Position()
	good := openTab(t, srv, "container=web")
	good.want("ready", "")
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "GET /api/live?container=web HTTP/1.1\r\nHost: %s\r\n\r\n", srv.Listener.Addr())
	for end := time.Now().Add(time.Second); streams() != 2 && time.Now().Before(end); time.Sleep(time.Millisecond) {
	}
	got := make(chan int)
	const count, size = 60, 512 << 10
	go func() {
		n := 0
		for e := range good.events {
			if n += len(e.Lines); n >= count {
				break
			}
		}
		got <- n
	}()
	body := strings.Repeat("x", size)
	for i := range count {
		began := time.Now()
		tell(t, h, mk("a", "web", time.Duration(i), body))
		if d := time.Since(began); d > time.Second {
			t.Errorf("storing line %d took %v", i, d)
		}
		time.Sleep(5 * time.Millisecond) // about 100 MB/s, which the good tab keeps up with
	}
	select {
	case n := <-got:
		if n != count {
			t.Errorf("the other tab got %d of %d", n, count)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the other tab was held up")
	}
	// Long before the 30 seconds that a batch may take.
	for end := time.Now().Add(2 * time.Second); streams() != 1; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d streams, want only the good one", streams())
		}
	}
	// Coming back, it gets every line it missed.
	back, n := openTab(t, srv, "container=web&after="+start.String()), 0
	for n < count {
		n += len(back.next().Lines)
	}
	if n != count {
		t.Errorf("%d lines after coming back, want %d", n, count)
	}
}

// slowClient stands for a connection to a browser that takes rate bytes a
// second. Its time does not pass: each write uses up some of the time limit that
// was set last.
type slowClient struct {
	http.ResponseWriter
	rate  int
	left  time.Duration
	spent time.Duration
	got   strings.Builder
}

func (c *slowClient) SetWriteDeadline(at time.Time) error {
	c.left = time.Until(at)
	return nil
}

func (c *slowClient) Flush() {}

func (c *slowClient) Write(p []byte) (int, error) {
	takes := time.Duration(len(p)) * time.Second / time.Duration(c.rate)
	if takes > c.left {
		c.spent += c.left
		return 0, os.ErrDeadlineExceeded
	}
	c.left -= takes
	c.spent += takes
	return c.got.Write(p)
}

// A line of 4 MB is too long for 30 seconds at 50 kB/s. A browser that keeps
// reading gets it anyway; one that reads next to nothing is cut after one limit.
func TestLiveLongLine(t *testing.T) {
	line := mk("a", "web", 0, strings.Repeat("x", 4_000_000))
	line.ID = 7
	upTo := live.Position{Run: "run", ID: 7}
	write := func(rate int) (*slowClient, error) {
		c := &slowClient{rate: rate}
		return c, (&stream{w: c, rc: http.NewResponseController(c)}).lines([]logline.Line{line}, upTo)
	}
	c, err := write(50_000)
	if err != nil {
		t.Fatalf("cut after %v and %d bytes: %v", c.spent, c.got.Len(), err)
	}
	data, ok := strings.CutPrefix(c.got.String(), "event: lines\ndata: ")
	var e liveEvent
	if err := json.Unmarshal([]byte(data), &e); !ok || err != nil || !strings.HasSuffix(data, "}\n\n") ||
		e.Position != "run.7" || len(e.Lines) != 1 || e.Lines[0].Text != line.Text {
		t.Errorf("%d bytes that are not the line's event: %v", c.got.Len(), err)
	}
	if c, err := write(100); err == nil || c.spent > 31*time.Second {
		t.Errorf("a browser that stopped reading: %v after %v", err, c.spent)
	}
}

// The same for a page of stored lines.
func TestLinesLongLine(t *testing.T) {
	text := strings.Repeat("x", 4_000_000)
	write := func(rate int) *slowClient {
		c := &slowClient{ResponseWriter: httptest.NewRecorder(), rate: rate, left: 30 * time.Second}
		(&handler{}).reply(c, http.StatusOK, map[string]any{"lines": toJSON([]logline.Line{mk("a", "web", 0, text)})})
		return c
	}
	c := write(50_000)
	var got struct{ Lines []jsonLine }
	if err := json.Unmarshal([]byte(c.got.String()), &got); err != nil || len(got.Lines) != 1 || got.Lines[0].Text != text {
		t.Errorf("cut after %v and %d bytes: %v", c.spent, c.got.Len(), err)
	}
	if c := write(100); c.got.Len() > 0 || c.spent > 31*time.Second {
		t.Errorf("a browser that stopped reading: %d bytes, %v", c.got.Len(), c.spent)
	}
}

func TestLiveEndsWithLogin(t *testing.T) {
	setup := func(t *testing.T) (*handler, *clock, *httptest.Server, string) {
		h, c := locked(t)
		h.beatTime = 20 * time.Millisecond
		return h, c, serve(t, h), cookieOf(t, h)
	}
	// The server under test is on a loopback name, where cookies work the same.
	t.Run("none without a login", func(t *testing.T) {
		_, _, srv, _ := setup(t)
		for _, cookie := range []string{"", cookieName + "=made-up"} {
			resp, err := http.DefaultClient.Do(request(srv.URL+"/api/live?container=web", cookie))
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 401 || strings.Contains(string(body), "event") {
				t.Errorf("%q: %d %s", cookie, resp.StatusCode, body)
			}
		}
	})
	t.Run("logging out", func(t *testing.T) {
		h, _, srv, cookie := setup(t)
		h.beatTime = time.Hour // it must not wait for that
		other := cookieOf(t, h)
		mine, theirs := openTab(t, srv, "container=web", "Cookie", cookie), openTab(t, srv, "container=web", "Cookie", other)
		mine.want("ready", "")
		theirs.want("ready", "")
		send(h, "POST", public, "/api/logout", "", "Cookie", cookie)
		mine.ends(time.Second)
		tell(t, h, mk("a", "web", 1, "after"))
		theirs.want("lines", "after")
	})
	t.Run("a new login in the same browser", func(t *testing.T) {
		h, _, srv, cookie := setup(t)
		h.beatTime = time.Hour
		tb := openTab(t, srv, "container=web", "Cookie", cookie)
		tb.want("ready", "")
		if rec := tryLogin(h, public, right, "Cookie", cookie); rec.Code != 200 {
			t.Fatal(rec.Code)
		}
		tb.ends(time.Second)
	})
	t.Run("after 30 days", func(t *testing.T) {
		_, c, srv, cookie := setup(t)
		tb := openTab(t, srv, "container=web", "Cookie", cookie)
		tb.want("ready", "")
		tb.want("beat", "")
		c.add(webauth.SessionLife)
		tb.ends(time.Second)
	})
	waitNoStream(t)
}

func request(url, cookie string) *http.Request {
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Cookie", cookie)
	return req
}

// pipeListener hands out one end of a net.Pipe: a connection with no buffer of
// its own, which works on synctest's clock, as a socket does not.
type pipeListener struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error {
	l.once.Do(func() { close(l.closed) })
	return nil
}

func (l *pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

// pipeConn is the hub's end, which tells when the hub closed it.
type pipeConn struct {
	net.Conn
	once     sync.Once
	closedAt chan time.Time
}

func (c *pipeConn) Close() error {
	c.once.Do(func() { c.closedAt <- time.Now() })
	return c.Conn.Close()
}

// servePipe runs Serve and asks it for target. It returns the browser's end of
// the connection, and when the hub closed its own. Call stop before the end of
// the synctest bubble.
func servePipe(t *testing.T, r Reader, target string) (conn net.Conn, closedAt <-chan time.Time, stop func()) {
	t.Helper()
	lis := &pipeListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, lis, r, live.New(nothing{}), nil, &safeBuf{}) }()
	browser, hub := net.Pipe()
	end := &pipeConn{Conn: hub, closedAt: make(chan time.Time, 1)}
	lis.conns <- end
	if _, err := fmt.Fprintf(browser, "GET %s HTTP/1.1\r\nHost: 127.0.0.1\r\nConnection: close\r\n\r\n", target); err != nil {
		t.Fatal(err)
	}
	return browser, end.closedAt, func() {
		browser.Close()
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

// atRate reads from r no faster than rate bytes a second.
type atRate struct {
	r    io.Reader
	rate int
}

func (a atRate) Read(p []byte) (int, error) {
	n, err := a.r.Read(p[:min(len(p), 1000)])
	time.Sleep(time.Duration(n) * time.Second / time.Duration(a.rate))
	return n, err
}

// download reads the answer on conn at rate and writes its body to dst. It
// returns an error when the answer breaks off.
func download(conn net.Conn, rate int, dst io.Writer) error {
	resp, err := http.ReadResponse(bufio.NewReader(atRate{conn, rate}), nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(dst, resp.Body)
	return err
}

// oneLine is a store with one line. It makes the line's text for each answer,
// and keeps nothing of it.
type oneLine struct {
	Reader
	text func() string
}

func (o oneLine) Between(context.Context, string, string, time.Time, time.Time, store.Cursor, int) ([]logline.Line, store.Cursor, error) {
	return []logline.Line{mk("a", "web", 0, o.text())}, store.Cursor{}, nil
}

// replies counts the goroutines that are sending an answer.
func replies() int {
	buf := make([]byte, 4<<20)
	return strings.Count(string(buf[:runtime.Stack(buf, true)]), "webapi.(*handler).reply(")
}

// heap is the memory in use, after what nothing holds any more is freed.
func heap() int64 {
	// More than once: encoding/json keeps its buffer for a collection or two.
	for range 4 {
		runtime.GC()
	}
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// An answer has 5 minutes in all, however steadily the browser takes it.
func TestLinesTotalLimit(t *testing.T) {
	// Zero bytes are written as \u0000 each, so this answer has about 24 MB.
	const zeros, size = 4_000_000, 6 * 4_000_000
	big := oneLine{text: func() string { return strings.Repeat("\x00", zeros) }}

	// At 3 kB/s each piece of 64 KiB is in time, so only the total limit cuts.
	t.Run("3 kB/s", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			before := heap()
			began := time.Now()
			conn, closedAt, stop := servePipe(t, big, "/api/lines?container=web")
			defer stop()
			got := make(chan error, 1)
			go func() { got <- download(conn, 3000, io.Discard) }()

			time.Sleep(time.Minute)
			if n := replies(); n != 1 {
				t.Errorf("%d answers being sent, want 1", n)
			}
			if held := heap() - before; held < size {
				t.Errorf("%d bytes held for a slow browser, want at least %d", held, size)
			}

			if err := <-got; err == nil {
				t.Error("the answer arrived whole")
			}
			if d := (<-closedAt).Sub(began); d <= 30*time.Second || d > 5*time.Minute {
				t.Errorf("cut after %v", d)
			}
			synctest.Wait()
			if n := replies(); n != 0 {
				t.Errorf("%d answers still being sent", n)
			}
			if held := heap() - before; held > size/4 {
				t.Errorf("%d bytes still held after the cut", held)
			}
		})
	})

	t.Run("1 kB/s", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			began := time.Now()
			conn, closedAt, stop := servePipe(t, big, "/api/lines?container=web")
			defer stop()
			if err := download(conn, 1000, io.Discard); err == nil {
				t.Error("the answer arrived whole")
			}
			if d := (<-closedAt).Sub(began); d > 5*time.Minute {
				t.Errorf("cut after %v", d)
			}
		})
	})

	t.Run("a long line at 50 kB/s", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			text := strings.Repeat("x", 4_000_000)
			conn, _, stop := servePipe(t, oneLine{text: func() string { return text }}, "/api/lines?container=web")
			defer stop()
			var body strings.Builder
			if err := download(conn, 50_000, &body); err != nil {
				t.Fatalf("cut after %d bytes: %v", body.Len(), err)
			}
			var got struct{ Lines []jsonLine }
			if err := json.Unmarshal([]byte(body.String()), &got); err != nil || len(got.Lines) != 1 || got.Lines[0].Text != text {
				t.Errorf("%d bytes that are not the line: %v", body.Len(), err)
			}
		})
	})
}

// The live stream has no total limit.
func TestLiveOutlastsLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		began := time.Now()
		conn, _, stop := servePipe(t, nil, "/api/live?container=web")
		defer stop()
		resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
		if err != nil {
			t.Fatal(err)
		}
		in := bufio.NewReader(resp.Body)
		for beats := 0; time.Since(began) < 11*time.Minute; {
			s, err := in.ReadString('\n')
			if err != nil {
				t.Fatalf("ended after %v and %d beats: %v", time.Since(began), beats, err)
			}
			if s == "event: beat\n" {
				beats++
			}
		}
		conn.Close()
		synctest.Wait()
		if n := streams(); n != 0 {
			t.Errorf("%d streams left after the browser went", n)
		}
	})
}

// stopsBetween is a connection whose stream is stopped while its second piece is
// written, which still succeeds.
type stopsBetween struct {
	http.ResponseWriter
	s      *stream
	writes int
}

func (w *stopsBetween) SetWriteDeadline(time.Time) error { return nil }

func (w *stopsBetween) Flush() {}

func (w *stopsBetween) Write(p []byte) (int, error) {
	if w.writes++; w.writes == 2 {
		w.s.stop()
	}
	return len(p), nil
}

// A stop between two pieces is remembered: the next one is not written.
func TestLiveStopBetweenPieces(t *testing.T) {
	w := &stopsBetween{}
	w.s = &stream{w: w, rc: http.NewResponseController(w)}
	if err := w.s.event("ready", positionJSON{"run.1"}); err != errOver {
		t.Errorf("the stopped event: %v", err)
	}
	if w.writes != 2 {
		t.Errorf("%d writes, want 2", w.writes)
	}
	if err := w.s.event("beat", positionJSON{"run.1"}); err != errOver || w.writes != 2 {
		t.Errorf("a later event: %v, %d writes", err, w.writes)
	}
}
