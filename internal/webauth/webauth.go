package webauth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"sync"
	"time"
)

const (
	// SessionLife is how long a login lasts. A restart of the hub ends it too.
	SessionLife = 30 * 24 * time.Hour

	// freeTries wrong passwords in a row cost no wait. After that each one
	// costs a wait, from firstWait, doubling up to longestWait.
	freeTries   = 5
	firstWait   = time.Second
	longestWait = 30 * time.Second
)

// ErrWrongPassword is Login's answer to a wrong password.
var ErrWrongPassword = errors.New("wrong password")

// WaitError is Login's answer when there were too many wrong passwords: it
// did not look at this one, and will not look at another before Wait is over.
type WaitError struct{ Wait time.Duration }

func (e *WaitError) Error() string {
	return fmt.Sprintf("too many wrong passwords; wait %v", e.Wait)
}

// Auth checks passwords and knows the browsers that are logged in. They are
// kept in memory only, so a restart logs every browser out.
type Auth struct {
	hash Hash
	now  func() time.Time

	// checking has room for one: the passwords are checked one after another,
	// so that many tries cannot use up the processor. Its holder alone uses
	// wrong and next.
	checking chan struct{}
	wrong    int       // wrong passwords in a row
	next     time.Time // when the next one may be checked

	mu sync.Mutex
	// By the hash of the session's value: what is in the hub's memory cannot be
	// used to log in.
	sessions map[[sha256.Size]byte]session
}

type session struct {
	ends time.Time
	// open is done when the session is ended before its time.
	open context.Context
	end  context.CancelFunc
}

// New returns an Auth for the password with this hash. now is the clock.
func New(h Hash, now func() time.Time) *Auth {
	return &Auth{hash: h, now: now, checking: make(chan struct{}, 1), sessions: map[[sha256.Size]byte]session{}}
}

// Login returns the value of a new session if the password is right.
// Otherwise the error is ErrWrongPassword, a *WaitError, or ctx's.
//
// The waits are for everyone together. Behind a proxy all visitors have the
// same address, and a header that names another one can be made up.
func (a *Auth) Login(ctx context.Context, password string) (string, error) {
	select {
	case a.checking <- struct{}{}:
		defer func() { <-a.checking }()
	case <-ctx.Done():
		return "", ctx.Err()
	}
	if wait := a.next.Sub(a.now()); wait > 0 {
		return "", &WaitError{Wait: wait}
	}
	if !a.hash.matches(password) {
		a.wrong++
		a.next = a.now().Add(waitAfter(a.wrong))
		return "", ErrWrongPassword
	}
	a.wrong, a.next = 0, time.Time{}

	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("random bytes: %w", err)
	}
	value := base64.RawURLEncoding.EncodeToString(b)
	// Round(0) drops the clock reading that stands still while a machine
	// sleeps, so the days are counted by the date.
	now := a.now().Round(0)
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, s := range a.sessions {
		if !now.Before(s.ends) {
			s.end()
			delete(a.sessions, key)
		}
	}
	s := session{ends: now.Add(SessionLife)}
	s.open, s.end = context.WithCancel(context.Background())
	a.sessions[sha256.Sum256([]byte(value))] = s
	return value, nil
}

// waitAfter is the wait after the n-th wrong password in a row.
func waitAfter(n int) time.Duration {
	if n < freeTries {
		return 0
	}
	wait := firstWait
	for ; n > freeTries && wait < longestWait; n-- {
		wait *= 2
	}
	return min(wait, longestWait)
}

// Valid reports whether value is a session that Login returned and that has
// not ended since.
func (a *Auth) Valid(value string) bool {
	_, ok := a.Open(value)
	return ok
}

// Open is Valid for a request that stays open. The context it returns is done
// when Logout ends the session. It does not notice that the session's days are
// over, because a timer stands still while a machine sleeps: ask Valid now and then.
func (a *Auth) Open(value string) (context.Context, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s, ok := a.sessions[sha256.Sum256([]byte(value))]
	if !ok || !a.now().Round(0).Before(s.ends) {
		return nil, false
	}
	return s.open, true
}

// Logout ends a session. One that does not exist is no error.
func (a *Auth) Logout(value string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	key := sha256.Sum256([]byte(value))
	if s, ok := a.sessions[key]; ok {
		s.end()
		delete(a.sessions, key)
	}
}
