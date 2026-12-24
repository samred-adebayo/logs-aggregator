package webapi

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/webauth"
)

const right = "made-up for tests 1"

var rightHash = sync.OnceValue(func() webauth.Hash {
	h, err := webauth.HashPassword(right)
	if err != nil {
		panic(err)
	}
	return h
})

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func locked(t *testing.T) (*handler, *clock) {
	t.Helper()
	c := &clock{t: base}
	return handle(newStore(t, mk("a", "web", 0, "x")), webauth.New(rightHash(), c.now), &safeBuf{}), c
}

// send makes one request to http://<host><path>, as the hub behind a tunnel sees it.
func send(h http.Handler, method, host, path, body string, hdr ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(body))
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Add(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

const public = "logs.example"

func tryLogin(h http.Handler, host, password string, hdr ...string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"password": password})
	return send(h, "POST", host, "/api/login", string(body), append([]string{"Content-Type", "application/json"}, hdr...)...)
}

// cookieOf logs in and returns the Cookie header that the browser sends from then on.
func cookieOf(t *testing.T, h http.Handler) string {
	t.Helper()
	rec := tryLogin(h, public, right)
	if rec.Code != 200 || len(rec.Result().Cookies()) != 1 {
		t.Fatalf("login: %d %s", rec.Code, rec.Body)
	}
	c := rec.Result().Cookies()[0]
	return c.Name + "=" + c.Value
}

func methodOf(r route) string {
	if r.post {
		return "POST"
	}
	return "GET"
}

// TestEveryRoute visits every route the handler has, so also one added later.
func TestEveryRoute(t *testing.T) {
	h, _ := locked(t)
	open := map[string]bool{"/api/login": true, "/api/logout": true, "/api/session": true}
	visit := func(when, cookie string, want func(path string) bool) {
		t.Helper()
		for path, r := range h.routes {
			if path == "/api/login" || path == "/api/logout" {
				continue // each has tests of its own
			}
			method := methodOf(r)
			if path == "/api/live" {
				method = "HEAD" // the answer to GET has no end
			}
			rec := send(h, method, public, path+"?container=web", "", "Cookie", cookie)
			if got := rec.Code == 200; got != want(path) || (!got && rec.Code != 401) {
				t.Errorf("%s: %s = %d %s", when, path, rec.Code, rec.Body)
			}
			if rec.Code == 401 && strings.TrimSpace(rec.Body.String()) != `{"error":"log in first"}` {
				t.Errorf("%s: %s says %s", when, path, rec.Body)
			}
		}
	}
	onlyOpen := func(path string) bool { return open[path] }
	every := func(string) bool { return true }
	for path, r := range h.routes {
		if r.public != open[path] {
			t.Errorf("%s: public = %t", path, r.public)
		}
	}
	if len(h.routes) < 5 {
		t.Fatalf("only %d routes", len(h.routes))
	}

	visit("no session", "", onlyOpen)
	visit("made-up session", cookieName+"=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA", onlyOpen)
	rec := tryLogin(h, public, "wrong")
	if rec.Code != 401 || len(rec.Result().Cookies()) != 0 {
		t.Errorf("wrong password: %d, %d cookies", rec.Code, len(rec.Result().Cookies()))
	}
	visit("after a wrong password", "", onlyOpen)

	cookie := cookieOf(t, h)
	visit("logged in", cookie, every)
	// A second cookie of the same name, from another site under the same domain.
	visit("logged in, with another cookie first", cookieName+"=x; "+cookie, every)

	if rec := send(h, "POST", public, "/api/logout", "", "Cookie", cookie); rec.Code != 200 {
		t.Errorf("logout: %d", rec.Code)
	}
	// The browser's copy still exists here: it is the hub that ended the session.
	visit("after logging out", cookie, onlyOpen)
}

func TestRouteWithoutDecision(t *testing.T) {
	h, _ := locked(t)
	served := 0
	h.routes["/api/later"] = route{serve: func(w http.ResponseWriter, _ *http.Request, _ url.Values) {
		served++
		h.reply(w, 200, "secret")
	}}
	if rec := send(h, "GET", public, "/api/later", ""); rec.Code != 401 || served != 0 {
		t.Errorf("no session: %d, served %d times", rec.Code, served)
	}
	if rec := send(h, "GET", public, "/api/later", "", "Cookie", cookieOf(t, h)); rec.Code != 200 || served != 1 {
		t.Errorf("logged in: %d, served %d times", rec.Code, served)
	}
	// Nor can a stranger learn which routes exist, or get past with another method or spelling.
	for _, path := range []string{"/api/nope", "/api", "/api/", "/api//lines", "/api/lines/", "/API/lines", "/nope", "//api/lines", "/assets/../api/lines"} {
		for _, method := range []string{"GET", "HEAD", "POST", "OPTIONS", "DELETE"} {
			if rec := send(h, method, public, path, ""); rec.Code != 401 {
				t.Errorf("%s %s: %d", method, path, rec.Code)
			}
		}
	}
}

func TestPageNeedsNoLogin(t *testing.T) {
	h, _ := locked(t)
	for path := range h.page {
		if rec := send(h, "GET", public, path, "", "Sec-Fetch-Site", "cross-site"); rec.Code != 200 {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
}

func TestSessionRoute(t *testing.T) {
	h, c := locked(t)
	ask := func(cookie string) string {
		return strings.TrimSpace(send(h, "GET", public, "/api/session", "", "Cookie", cookie).Body.String())
	}
	if got := ask(""); got != `{"expired":false,"logged_in":false,"password":true}` {
		t.Errorf("logged out: %s", got)
	}
	cookie := cookieOf(t, h)
	if got := ask(cookie); got != `{"expired":false,"logged_in":true,"password":true}` {
		t.Errorf("logged in: %s", got)
	}
	c.add(webauth.SessionLife)
	if got := ask(cookie); got != `{"expired":true,"logged_in":false,"password":true}` {
		t.Errorf("after 30 days: %s", got)
	}
}

func TestNoPassword(t *testing.T) {
	h := handle(newStore(t), nil, &safeBuf{})
	rec := get(t, h, "/api/session")
	if rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"expired":false,"logged_in":true,"password":false}` {
		t.Errorf("session: %d %s", rec.Code, rec.Body)
	}
	for _, path := range []string{"/api/login", "/api/logout"} {
		if rec := send(h, "POST", "127.0.0.1:7071", path, "{}"); rec.Code != 404 {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	// Any other name is still refused, the new route too.
	for _, path := range []string{"/", "/api/session", "/api/containers"} {
		if rec := send(h, "GET", public, path, ""); rec.Code != 403 {
			t.Errorf("%s as %s: %d", path, public, rec.Code)
		}
	}
}

func TestCookie(t *testing.T) {
	h, _ := locked(t)
	for host, secure := range map[string]bool{
		"localhost:7071": false, "127.0.0.1:7071": false, "[::1]:7071": false,
		public: true, "logs.example:8443": true, "192.168.1.2:7071": true, "localhost.example": true, "127.0.0.1.example": true,
	} {
		in := tryLogin(h, host, right, "Origin", "http://"+host)
		out := send(h, "POST", host, "/api/logout", "", "Origin", "http://"+host)
		for what, rec := range map[string]*httptest.ResponseRecorder{"login": in, "logout": out} {
			if rec.Code != 200 || len(rec.Result().Cookies()) != 1 {
				t.Fatalf("%s as %s: %d, %v", what, host, rec.Code, rec.Result().Cookies())
			}
			c := rec.Result().Cookies()[0]
			if !c.HttpOnly || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" || c.Secure != secure {
				t.Errorf("%s as %s: HttpOnly %t, SameSite %v, Path %q, Domain %q, Secure %t", what, host, c.HttpOnly, c.SameSite, c.Path, c.Domain, c.Secure)
			}
			if what == "login" && (c.MaxAge != 30*24*60*60 || len(c.Value) != 43) {
				t.Errorf("login as %s: MaxAge %d, %d characters", host, c.MaxAge, len(c.Value))
			}
			if what == "logout" && (c.MaxAge != -1 || c.Value != "") {
				t.Errorf("logout as %s: MaxAge %d, %d characters", host, c.MaxAge, len(c.Value))
			}
		}
	}
	// A header anyone can send changes nothing.
	rec := tryLogin(h, public, right, "X-Forwarded-Host", "localhost", "X-Forwarded-Proto", "http", "Forwarded", "host=localhost")
	if !rec.Result().Cookies()[0].Secure {
		t.Error("a forwarding header took Secure away")
	}
}

func TestLoginTwice(t *testing.T) {
	h, _ := locked(t)
	first := cookieOf(t, h)
	rec := tryLogin(h, public, right, "Cookie", first)
	if rec.Code != 200 {
		t.Fatalf("second login: %d", rec.Code)
	}
	if send(h, "GET", public, "/api/containers", "", "Cookie", first).Code != 401 {
		t.Error("the session that was replaced still works")
	}
}

func TestLoginSlowsDown(t *testing.T) {
	h, c := locked(t)
	cookie := cookieOf(t, h)
	for range 5 {
		if rec := tryLogin(h, public, "wrong"); rec.Code != 401 {
			t.Fatalf("wrong: %d", rec.Code)
		}
	}
	c.add(300 * time.Millisecond)
	// Another address or name makes no difference.
	rec := tryLogin(h, "other.example", right, "X-Forwarded-For", "203.0.113.9")
	if rec.Code != 429 || rec.Header().Get("Retry-After") != "1" || len(rec.Result().Cookies()) != 0 {
		t.Errorf("sixth: %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	if rec := send(h, "GET", public, "/api/containers", "", "Cookie", cookie); rec.Code != 200 {
		t.Errorf("a browser that is logged in: %d", rec.Code)
	}
	c.add(700 * time.Millisecond)
	if rec := tryLogin(h, public, right); rec.Code != 200 {
		t.Errorf("after the wait: %d", rec.Code)
	}
}

func TestOtherSites(t *testing.T) {
	h, _ := locked(t)
	cookie := cookieOf(t, h)
	for _, hdr := range [][]string{
		{"Sec-Fetch-Site", "cross-site"},
		{"Sec-Fetch-Site", "same-site"},
		{"Origin", "https://evil.example"},
		{"Origin", "https://logs.example:8443"},
		{"Origin", "https://logs.example.evil.example"},
		{"Origin", "null"},
	} {
		// Even if a browser sent the cookie along.
		hdr = append(hdr, "Cookie", cookie)
		answers := map[string]*httptest.ResponseRecorder{
			"login":      tryLogin(h, public, right, hdr...),
			"logout":     send(h, "POST", public, "/api/logout", "", hdr...),
			"session":    send(h, "GET", public, "/api/session", "", hdr...),
			"containers": send(h, "GET", public, "/api/containers", "", hdr...),
			"lines":      send(h, "GET", public, "/api/lines?container=web", "", hdr...),
		}
		for what, rec := range answers {
			if rec.Code != 403 || len(rec.Result().Cookies()) != 0 {
				t.Errorf("%v: %s = %d", hdr[:2], what, rec.Code)
			}
			for k := range rec.Header() {
				if strings.HasPrefix(k, "Access-Control-") {
					t.Errorf("%v: %s has header %s", hdr[:2], what, k)
				}
			}
		}
		if hdr[0] == "Origin" && !strings.Contains(answers["login"].Body.String(), "Host header") {
			t.Errorf("%v: no word about the proxy: %s", hdr[:2], answers["login"].Body)
		}
	}
	if rec := send(h, "GET", public, "/api/containers", "", "Cookie", cookie); rec.Code != 200 {
		t.Errorf("another site ended the session: %d", rec.Code)
	}
	// What a form on another site can send, from a browser that names no origin.
	for _, ct := range []string{"", "text/plain", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x"} {
		if rec := send(h, "POST", public, "/api/login", `{"password":"`+right+`"}`, "Content-Type", ct); rec.Code != 415 {
			t.Errorf("type %q: %d", ct, rec.Code)
		}
	}
}

func TestLoginBadRequest(t *testing.T) {
	h, _ := locked(t)
	for body, want := range map[string]int{
		"": 400, "{}": 400, `{"password":""}`: 400, `{"password":5}`: 400, `"` + right + `"`: 400, `{"password":"` + right: 400,
		`{"password":"` + strings.Repeat("a", maxBody) + `"}`: 413,
	} {
		rec := send(h, "POST", public, "/api/login", body, "Content-Type", "application/json")
		if rec.Code != want || strings.Contains(rec.Body.String(), right) {
			t.Errorf("%.40q: %d %s", body, rec.Code, rec.Body)
		}
	}
	for _, path := range []string{"/api/login", "/api/logout"} {
		if rec := send(h, "GET", public, path, ""); rec.Code != 405 || rec.Header().Get("Allow") != "POST" {
			t.Errorf("GET %s: %d, Allow %q", path, rec.Code, rec.Header().Get("Allow"))
		}
	}
	// None of these counts as a wrong password, and the longest one fits.
	long, _ := json.Marshal(strings.Repeat("\u2028", webauth.MaxPassword/3))
	if rec := send(h, "POST", public, "/api/login", `{"password":`+string(long)+`}`, "Content-Type", "application/json"); rec.Code != 401 {
		t.Errorf("the longest password: %d", rec.Code)
	}
	cookieOf(t, h)
}

// A visitor who sends a password byte by byte must not keep others from logging in.
func TestSlowSender(t *testing.T) {
	h, _ := locked(t)
	srv := httptest.NewServer(h)
	defer srv.Close()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	fmt.Fprintf(conn, "POST /api/login HTTP/1.1\r\nHost: %s\r\nContent-Type: application/json\r\nContent-Length: 40\r\n\r\n{", srv.Listener.Addr())
	resp, err := http.Post(srv.URL+"/api/login", "application/json", strings.NewReader(`{"password":"`+right+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("login meanwhile: %d", resp.StatusCode)
	}
}

// The hub gives up on a request whose body never ends, whatever the route.
func TestBodyTime(t *testing.T) {
	h, _ := locked(t)
	if h.bodyTime != 10*time.Second {
		t.Errorf("limit = %v", h.bodyTime)
	}
	h.bodyTime = 200 * time.Millisecond
	srv := httptest.NewServer(h)
	defer srv.Close()
	for _, start := range []string{"POST /api/login", "POST /api/logout", "GET /api/containers", "POST /"} {
		t.Run(start, func(t *testing.T) {
			conn, err := net.Dial("tcp", srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { conn.Close() })
			fmt.Fprintf(conn, "%s HTTP/1.1\r\nHost: x\r\nContent-Type: application/json\r\nContent-Length: 40\r\n\r\n{", start)
			conn.SetReadDeadline(time.Now().Add(5 * time.Second))
			if _, err := io.Copy(io.Discard, bufio.NewReader(conn)); err != nil {
				t.Errorf("still open after 5s: %v", err)
			}
		})
	}
}

func TestSearchNeedsLogin(t *testing.T) {
	h, _ := locked(t)
	rec := send(h, "GET", public, "/api/lines?text=x", "")
	if rec.Code != 401 || strings.TrimSpace(rec.Body.String()) != `{"error":"log in first"}` {
		t.Errorf("no session: %d %s", rec.Code, rec.Body)
	}
	rec = send(h, "GET", public, "/api/lines?text=x", "", "Cookie", cookieOf(t, h))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"text":"x"`) {
		t.Errorf("logged in: %d %s", rec.Code, rec.Body)
	}
}

func TestErrorsNeedLogin(t *testing.T) {
	h, _ := locked(t)
	cookie := cookieOf(t, h)
	for _, target := range []string{
		"/api/containers?errors_since=2026-12-06T14:00:00Z",
		"/api/lines?container=web&errors=only",
		"/api/lines?errors=only&text=x",
		"/api/containers?errors_since=x",
		"/api/lines?container=web&errors=x",
	} {
		rec := send(h, "GET", public, target, "")
		if rec.Code != 401 || strings.TrimSpace(rec.Body.String()) != `{"error":"log in first"}` {
			t.Errorf("%s, no session: %d %s", target, rec.Code, rec.Body)
		}
		code := 200
		if strings.HasSuffix(target, "=x") && !strings.HasSuffix(target, "text=x") {
			code = 400
		}
		if rec = send(h, "GET", public, target, "", "Cookie", cookie); rec.Code != code {
			t.Errorf("%s, logged in: %d %s", target, rec.Code, rec.Body)
		}
	}
}
