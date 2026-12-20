package webapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/webauth"
)

const (
	cookieName = "logs_aggregator_session"

	// maxBody has room for the longest password with every character written as
	// a JSON escape. No other request has a body.
	maxBody  = 8 << 10
	bodyTime = 10 * time.Second
)

// limitBody bounds what a request may send after its header, and how long it
// may take. The server has no such limit for all requests (ReadTimeout),
// because it would also end an answer that takes long, such as a live stream.
func (h *handler) limitBody(w http.ResponseWriter, r *http.Request) {
	if r.ContentLength == 0 {
		return
	}
	// The error says that w is not a network connection, as in a test.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(h.bodyTime))
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
}

// loggedIn reports whether the request may read what is behind the login.
func (h *handler) loggedIn(r *http.Request) bool {
	if h.auth == nil {
		return true
	}
	_, ok := h.openSession(r)
	return ok
}

// openSession returns the session that lets the request in, if there is one.
func (h *handler) openSession(r *http.Request) (string, bool) {
	if h.auth == nil {
		return "", false
	}
	// All of them: another site under the same domain can add a cookie with the
	// same name, and a browser may send that one first.
	for _, c := range r.CookiesNamed(cookieName) {
		if h.auth.Valid(c.Value) {
			return c.Value, true
		}
	}
	return "", false
}

// endSessions ends the sessions that the request's browser holds.
func (h *handler) endSessions(r *http.Request) {
	for _, c := range r.CookiesNamed(cookieName) {
		h.auth.Logout(c.Value)
	}
}

// setCookie gives the browser a session, or with "" takes it away.
func setCookie(w http.ResponseWriter, r *http.Request, session string) {
	c := &http.Cookie{
		Name:  cookieName,
		Value: session,
		Path:  "/",
		// Scripts can't read it, and other sites can't have it sent.
		HttpOnly: true,
		SameSite: http.SameSiteStrictMode,
		// The hub itself speaks plain HTTP, so it can't tell whether the browser
		// used HTTPS. It asks for it everywhere but on this machine, where Safari
		// would refuse the cookie.
		Secure: !isLoopbackHost(r.Host),
		MaxAge: int(webauth.SessionLife / time.Second),
	}
	if session == "" {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

// session tells the page whether the hub has a password, and whether this
// browser is logged in. "expired" says that it still holds a session which no
// longer counts: the login ran out or the hub restarted. Logging out takes the
// cookie away, so after that it is false.
func (h *handler) session(w http.ResponseWriter, r *http.Request, _ url.Values) {
	in := h.loggedIn(r)
	h.reply(w, http.StatusOK, map[string]bool{
		"password": h.auth != nil, "logged_in": in, "expired": !in && len(r.CookiesNamed(cookieName)) > 0,
	})
}

// login takes {"password":"..."}. Its answers never quote what was sent.
func (h *handler) login(w http.ResponseWriter, r *http.Request, _ url.Values) {
	// A form on another site can't send this type.
	if t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || t != "application/json" {
		h.fail(w, http.StatusUnsupportedMediaType, "send the password as JSON")
		return
	}
	// Read it all before waiting for a turn, so a slow sender holds up nobody.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		if tooBig := (*http.MaxBytesError)(nil); errors.As(err, &tooBig) {
			h.fail(w, http.StatusRequestEntityTooLarge, "the request is too large")
			return
		}
		h.fail(w, http.StatusBadRequest, "the request could not be read")
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
	var sent struct {
		Password string `json:"password"`
	}
	if json.Unmarshal(body, &sent) != nil || sent.Password == "" {
		h.fail(w, http.StatusBadRequest, `want {"password":"..."}`)
		return
	}
	session, err := h.auth.Login(r.Context(), sent.Password)
	var wait *webauth.WaitError
	switch {
	case err == nil:
	case errors.Is(err, webauth.ErrWrongPassword):
		h.fail(w, http.StatusUnauthorized, "wrong password")
		return
	case errors.As(err, &wait):
		seconds := int((wait.Wait + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", fmt.Sprint(seconds))
		h.fail(w, http.StatusTooManyRequests, "too many wrong passwords; try again in %d s", seconds)
		return
	default:
		h.storeError(w, r, err)
		return
	}
	h.endSessions(r) // the new one takes its place
	setCookie(w, r, session)
	h.reply(w, http.StatusOK, map[string]bool{"logged_in": true})
}

// logout ends the session in the hub, so a copy of the cookie is worthless too.
func (h *handler) logout(w http.ResponseWriter, r *http.Request, _ url.Values) {
	h.endSessions(r)
	setCookie(w, r, "")
	h.reply(w, http.StatusOK, map[string]bool{"logged_in": false})
}
