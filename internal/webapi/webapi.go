// Package webapi serves the hub's web page (ADR 0031) and, for that page, stored
// lines as a read-only JSON API (ADR 0030), and new lines as they arrive (ADR 0032). With a password (ADR 0037), everything
// but the page's files and the login itself needs a session. Without one it answers
// only on the same machine: it refuses a Host that is not loopback. The API also
// refuses requests a browser marks as coming from another origin, and sends no CORS
// headers.
package webapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/samred-adebayo/logs-aggregator/internal/live"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/store"
	"github.com/samred-adebayo/logs-aggregator/internal/webauth"
	"github.com/samred-adebayo/logs-aggregator/web"
)

const (
	defaultLimit = 500
	maxLimit     = 1000
	timeLayout   = "2006-01-02T15:04:05.000000000Z07:00"
	// answerTime is how long a whole JSON answer may take on its way to the
	// browser, however steadily the browser takes it.
	answerTime = 5 * time.Minute
)

// Reader is the part of the store the API reads.
type Reader interface {
	Containers(ctx context.Context, host string) ([]store.Container, error)
	Between(ctx context.Context, host, container string, start, end time.Time, after store.Cursor, n int) ([]logline.Line, store.Cursor, error)
	BetweenNewest(ctx context.Context, host, container string, start, end time.Time, before store.Cursor, n int) ([]logline.Line, store.Cursor, error)
	Search(ctx context.Context, host, container, text string, start, end time.Time, before store.Cursor, n int) ([]logline.Line, store.Cursor, bool, error)
	Errors(ctx context.Context, host, container, text string, start, end time.Time, at store.Cursor, n int, newest bool) ([]logline.Line, store.Cursor, bool, error)
	ErrorsSince(ctx context.Context, host string, since time.Time) ([]store.ContainerErrors, error)
}

type containerJSON struct {
	Host      string `json:"host"`
	Container string `json:"container"`
}

// containerErrorsJSON is a container when errors_since is given. Errors is null
// when the count is not known yet.
type containerErrorsJSON struct {
	containerJSON
	Errors *int64 `json:"errors"`
}

type lineJSON struct {
	// Cursor is the line's place in the order of time: "<ts>.<id>", as in next.
	// No two stored lines have the same one.
	Cursor         string `json:"cursor"`
	Time           string `json:"time"`
	Host           string `json:"host"`
	Container      string `json:"container"`
	Stream         string `json:"stream"`
	Error          bool   `json:"error"` // by logline.IsError, whatever the stream
	Text           string `json:"text"`
	TextBase64     string `json:"text_base64,omitempty"`
	ContainerID    string `json:"container_id"`
	Image          string `json:"image"`
	ComposeProject string `json:"compose_project"`
	ComposeService string `json:"compose_service"`
}

// route is one path of the API. The zero value of public is the safe one: a
// route that says nothing about it needs a session.
type route struct {
	serve func(http.ResponseWriter, *http.Request, url.Values)
	// post makes the route take POST instead of GET and HEAD.
	post bool
	// public opens the route to visitors who are not logged in.
	public bool
}

type handler struct {
	r      Reader
	tail   *live.Tail
	auth   *webauth.Auth // nil when the hub has no password
	errOut io.Writer
	page   map[string]pageFile
	routes map[string]route
	// bodyTime is how long a request's body may take.
	bodyTime time.Duration
	// beatTime is how often a quiet stream gives a sign of life.
	beatTime time.Duration
}

// NewHandler returns the handler for the page and its API. With a nil auth
// there is no login, and only this machine gets an answer. tail stands in front
// of the store that r reads. Store errors are written to errOut, one line each.
func NewHandler(r Reader, tail *live.Tail, auth *webauth.Auth, errOut io.Writer) http.Handler {
	return newHandler(r, tail, auth, errOut)
}

func newHandler(r Reader, tail *live.Tail, auth *webauth.Auth, errOut io.Writer) *handler {
	page, err := pageFiles(web.Files())
	if err != nil {
		panic(err) // the files are inside the binary, so reading them cannot fail
	}
	h := &handler{r: r, tail: tail, auth: auth, errOut: errOut, page: page, bodyTime: bodyTime, beatTime: beatTime}
	h.routes = map[string]route{
		"/api/containers": {serve: h.containers},
		"/api/lines":      {serve: h.lines},
		"/api/live":       {serve: h.live},
		"/api/session":    {serve: h.session, public: true},
	}
	if auth != nil {
		h.routes["/api/login"] = route{serve: h.login, post: true, public: true}
		h.routes["/api/logout"] = route{serve: h.logout, post: true, public: true}
	}
	return h
}

func (h *handler) reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	data, err := json.Marshal(v)
	if err != nil {
		panic(err) // every answer is made of plain texts and numbers
	}
	w.WriteHeader(status)
	// In place of the server's limit of 30 seconds, because a page of very long
	// lines takes minutes on a slow connection: each piece has sendTime, and all
	// of them together have answerTime.
	rc := http.NewResponseController(w)
	end := time.Now().Add(answerTime)
	for piece := range slices.Chunk(append(data, '\n'), sendBytes) {
		by := time.Now().Add(sendTime)
		if end.Before(by) {
			by = end
		}
		// The error says that w is not a network connection, as in a test.
		_ = rc.SetWriteDeadline(by)
		if _, err := w.Write(piece); err != nil {
			return
		}
	}
}

func (h *handler) fail(w http.ResponseWriter, status int, format string, a ...any) {
	h.reply(w, status, map[string]string{"error": fmt.Sprintf(format, a...)})
}

// isLoopbackHost reports whether a Host header, with any port, names this machine.
func isLoopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	} else {
		host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// otherSite says why the request, whose Host is already checked, does not come
// from the hub's own page, or "" when it may.
func otherSite(r *http.Request) string {
	if s := r.Header.Get("Sec-Fetch-Site"); s != "" && s != "same-origin" && s != "none" {
		return "this API answers only the hub's own page"
	}
	if o := r.Header.Get("Origin"); o != "" {
		u, err := url.Parse(o)
		if err != nil || u.Host != r.Host {
			return "this request seems to come from another site; if a proxy stands in front of the hub, it must pass on the Host header unchanged"
		}
	}
	return ""
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.limitBody(w, r)
	if h.auth == nil && !isLoopbackHost(r.Host) {
		h.fail(w, http.StatusForbidden, "the hub's page answers only on this machine")
		return
	}
	// The page's files hold no log data, so they need no login, and they skip the
	// cross-site check: with it, following a link to the page from another site
	// would fail.
	if file, ok := h.page[r.URL.Path]; ok {
		if h.allowGet(w, r) {
			h.servePage(w, r, file)
		}
		return
	}
	if why := otherSite(r); why != "" {
		h.fail(w, http.StatusForbidden, "%s", why)
		return
	}
	// The one check in front of everything else. It comes before the question
	// whether the path exists, and only a route that says so is let past it.
	route, ok := h.routes[r.URL.Path]
	if !route.public && !h.loggedIn(r) {
		h.fail(w, http.StatusUnauthorized, "log in first")
		return
	}
	if !ok {
		h.fail(w, http.StatusNotFound, "not found")
		return
	}
	if route.post {
		if r.Method != http.MethodPost {
			h.wrongMethod(w, "POST")
			return
		}
	} else if !h.allowGet(w, r) {
		return
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		h.fail(w, http.StatusBadRequest, "bad query string: %v", err)
		return
	}
	route.serve(w, r, q)
}

// allowGet reports whether the method is GET or HEAD, and answers if it is not.
func (h *handler) allowGet(w http.ResponseWriter, r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		return true
	}
	h.wrongMethod(w, "GET, HEAD")
	return false
}

func (h *handler) wrongMethod(w http.ResponseWriter, allow string) {
	w.Header().Set("Allow", allow)
	h.fail(w, http.StatusMethodNotAllowed, "method not allowed")
}

func (h *handler) storeError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() == nil {
		fmt.Fprintf(h.errOut, "hub: %v\n", err)
	}
	h.fail(w, http.StatusInternalServerError, "internal error")
}

func (h *handler) containers(w http.ResponseWriter, r *http.Request, q url.Values) {
	if q.Get("errors_since") != "" {
		h.containerErrors(w, r, q)
		return
	}
	cs, err := h.r.Containers(r.Context(), q.Get("host"))
	if err != nil {
		h.storeError(w, r, err)
		return
	}
	out := make([]containerJSON, 0, len(cs))
	for _, c := range cs {
		out = append(out, containerJSON{Host: c.Host, Container: c.Name})
	}
	h.reply(w, http.StatusOK, map[string]any{"containers": out})
}

// containerErrors is containers with the number of error lines since a time.
func (h *handler) containerErrors(w http.ResponseWriter, r *http.Request, q url.Values) {
	since, err := parseTime(q, "errors_since")
	if err != nil {
		h.fail(w, http.StatusBadRequest, "%v", err)
		return
	}
	cs, err := h.r.ErrorsSince(r.Context(), q.Get("host"), since)
	if err != nil {
		h.storeError(w, r, err)
		return
	}
	out := make([]containerErrorsJSON, 0, len(cs))
	for _, c := range cs {
		j := containerErrorsJSON{containerJSON: containerJSON{Host: c.Host, Container: c.Name}}
		if c.Known {
			j.Errors = &c.Errors
		}
		out = append(out, j)
	}
	h.reply(w, http.StatusOK, map[string]any{"containers": out})
}

func parseTime(q url.Values, name string) (time.Time, error) {
	s := q.Get(name)
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s: %q is not an RFC 3339 time; write a + in an offset as %%2B, or use Z", name, s)
	}
	return t, nil
}

func parseInt(s string) (int64, bool) {
	v, err := strconv.ParseInt(s, 10, 64)
	return v, err == nil && strconv.FormatInt(v, 10) == s
}

// parseCursor reads "<ts>.<id>": two base-10 int64 values, the id at least 1.
func parseCursor(s string) (store.Cursor, bool) {
	a, b, ok := strings.Cut(s, ".")
	if !ok {
		return store.Cursor{}, false
	}
	ts, ok1 := parseInt(a)
	id, ok2 := parseInt(b)
	if !ok1 || !ok2 || id < 1 {
		return store.Cursor{}, false
	}
	return store.Cursor{TS: ts, ID: id}, true
}

// readable replaces each invalid byte of s with U+FFFD, one for one.
func readable(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	return string([]rune(s))
}

func (h *handler) lines(w http.ResponseWriter, r *http.Request, q url.Values) {
	// A search (ADR 0077) may name no container; the text is taken as it is.
	container, text := q.Get("container"), q.Get("text")
	if container == "" && text == "" {
		h.fail(w, http.StatusBadRequest, "container is required")
		return
	}
	start, err := parseTime(q, "start")
	if err != nil {
		h.fail(w, http.StatusBadRequest, "%v", err)
		return
	}
	end, err := parseTime(q, "end")
	if err != nil {
		h.fail(w, http.StatusBadRequest, "%v", err)
		return
	}
	limit := defaultLimit
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxLimit {
			h.fail(w, http.StatusBadRequest, "limit must be a whole number from 1 to %d", maxLimit)
			return
		}
		limit = n
	}
	var after store.Cursor
	if s := q.Get("cursor"); s != "" {
		var ok bool
		if after, ok = parseCursor(s); !ok {
			h.fail(w, http.StatusBadRequest, "cursor is not one this API gave")
			return
		}
	}
	read := h.r.Between
	switch q.Get("order") {
	case "":
	case "oldest":
		if text != "" {
			h.fail(w, http.StatusBadRequest, "order must be newest, or left out, with text: a search is newest first")
			return
		}
	case "newest":
		read = h.r.BetweenNewest
	default:
		h.fail(w, http.StatusBadRequest, "order must be oldest or newest")
		return
	}
	errorsOnly := false
	switch q.Get("errors") {
	case "":
	case "only":
		errorsOnly = true
	default:
		h.fail(w, http.StatusBadRequest, "errors must be only, or left out")
		return
	}
	// Before reading: a line that is stored meanwhile comes after this position,
	// so a page that goes live from here misses none.
	position := h.tail.Position()
	var lines []logline.Line
	var cur store.Cursor
	var more bool
	if errorsOnly {
		// With text, the order is that of a search.
		newest := text != "" || q.Get("order") == "newest"
		lines, cur, more, err = h.r.Errors(r.Context(), q.Get("host"), container, text, start, end, after, limit, newest)
	} else if text != "" {
		lines, cur, more, err = h.r.Search(r.Context(), q.Get("host"), container, text, start, end, after, limit)
	} else {
		lines, cur, err = read(r.Context(), q.Get("host"), container, start, end, after, limit)
		more = store.Full(lines, limit)
	}
	if err != nil {
		h.storeError(w, r, err)
		return
	}
	var next *string
	if more {
		s := cursorText(cur)
		next = &s
	}
	h.reply(w, http.StatusOK, map[string]any{"lines": toJSON(lines), "next": next, "position": position.String()})
}

func cursorText(c store.Cursor) string { return fmt.Sprintf("%d.%d", c.TS, c.ID) }

func toJSON(lines []logline.Line) []lineJSON {
	out := make([]lineJSON, 0, len(lines))
	for _, l := range lines {
		j := lineJSON{
			Cursor: cursorText(store.Cursor{TS: l.Time.UnixNano(), ID: l.ID}),
			Time:   l.Time.UTC().Format(timeLayout), Host: l.Host, Container: l.Container,
			Stream: l.Stream.String(), Error: logline.IsError(l.Text), Text: readable(l.Text),
			ContainerID: l.ContainerID, Image: l.Image, ComposeProject: l.ComposeProject, ComposeService: l.ComposeService,
		}
		if !utf8.ValidString(l.Text) {
			j.TextBase64 = base64.StdEncoding.EncodeToString([]byte(l.Text))
		}
		out = append(out, j)
	}
	return out
}

// Serve serves the page and its API on lis until ctx is done, then stops within about half
// a second and returns nil. It returns the error if the server fails first.
func Serve(ctx context.Context, lis net.Listener, r Reader, tail *live.Tail, auth *webauth.Auth, errOut io.Writer) error {
	srv := &http.Server{
		Handler:           NewHandler(r, tail, auth, errOut),
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      30 * time.Second, // a JSON answer and a live stream set their own
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
		ErrorLog:          log.New(errOut, "hub: web: ", 0),
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(lis) }()
	select {
	case err := <-done:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		srv.Close()
	}
	<-done
	return nil
}
