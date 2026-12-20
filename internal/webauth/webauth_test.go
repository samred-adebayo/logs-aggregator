package webauth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const right = "made-up for tests 1"

// rightHash is made once: hashing is slow on purpose.
var rightHash = sync.OnceValue(func() Hash {
	h, err := HashPassword(right)
	if err != nil {
		panic(err)
	}
	return h
})

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newAuth() (*Auth, *clock) {
	c := &clock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	return New(rightHash(), c.now), c
}

func login(t *testing.T, a *Auth) string {
	t.Helper()
	s, err := a.Login(context.Background(), right)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func wrong(t *testing.T, a *Auth) {
	t.Helper()
	if s, err := a.Login(context.Background(), "wrong"); s != "" || !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("wrong password: session %t, err %v", s != "", err)
	}
}

func waits(t *testing.T, a *Auth, password string, want time.Duration) {
	t.Helper()
	s, err := a.Login(context.Background(), password)
	var w *WaitError
	if s != "" || !errors.As(err, &w) || w.Wait != want {
		t.Fatalf("session %t, err %v; want a wait of %v", s != "", err, want)
	}
}

func TestCheckPassword(t *testing.T) {
	for _, p := range []string{"twelve chars", "éééééééééééé", strings.Repeat("a", MaxPassword)} {
		if err := CheckPassword(p); err != nil {
			t.Errorf("%d bytes: %v", len(p), err)
		}
	}
	for _, p := range []string{"", "elevenchars", "ééééééééééé", strings.Repeat("a", MaxPassword+1), "long enough\xff\xff", "long\tenough tab", "long enough\x1b[D"} {
		err := CheckPassword(p)
		if err == nil {
			t.Errorf("%q: accepted", p)
		} else if p != "" && strings.Contains(err.Error(), p) {
			t.Errorf("%q: quoted in %q", p, err)
		}
		if _, err := HashPassword(p); err == nil {
			t.Errorf("%q: hashed", p)
		}
	}
}

func TestHash(t *testing.T) {
	h := rightHash()
	if !h.matches(right) {
		t.Error("the right password does not match")
	}
	for _, p := range []string{"", right + " ", strings.ToUpper(right)} {
		if h.matches(p) {
			t.Errorf("%q matches", p)
		}
	}
	if (Hash{}).matches("") {
		t.Error("an empty hash matches")
	}
	again, err := HashPassword(right)
	if err != nil || again.line() == h.line() {
		t.Errorf("the same password twice gives the same hash, err %v", err)
	}
	if strings.Contains(h.line(), right) {
		t.Error("the hash holds the password")
	}
}

func TestFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "login")
	if err := Save(context.Background(), path, rightHash()); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v, err %v", info.Mode(), err)
	}
	h, err := Load(path)
	if err != nil || h.line() != rightHash().line() {
		t.Errorf("read back: same %t, err %v", h.line() == rightHash().line(), err)
	}
	// A second password takes the place of the first.
	other, err := HashPassword("another made-up one")
	if err != nil {
		t.Fatal(err)
	}
	if err := Save(context.Background(), path, other); err != nil {
		t.Fatal(err)
	}
	if h, err = Load(path); err != nil || !h.matches("another made-up one") || h.matches(right) {
		t.Errorf("replaced: err %v", err)
	}
}

func TestLoadRefuses(t *testing.T) {
	dir := t.TempDir()
	good := strings.TrimSpace(rightHash().line())
	parts := strings.Split(good, "$")
	with := func(i int, v string) string {
		p := append([]string{}, parts...)
		p[i] = v
		return strings.Join(p, "$")
	}
	for name, body := range map[string]string{
		"empty": "", "plain password": right, "cut off": good[:len(good)-5], "other scheme": with(0, "md5"),
		"few rounds": with(1, "1000"), "endless rounds": with(1, "999999999"), "no number": with(1, "x"),
		"no salt": with(2, ""), "no key": with(3, ""), "bad base64": with(3, strings.Repeat("!", 43)),
		"more": good + "$x", "two lines": good + "\n" + good, "zeros": strings.Repeat("\x00", 10000),
	} {
		path := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if !strings.Contains(err.Error(), path) || strings.Contains(err.Error(), parts[3]) || strings.Contains(err.Error(), right) {
			t.Errorf("%s: %v", name, err)
		}
		// Nor is such a file replaced: it may be something else.
		if err := Save(context.Background(), path, rightHash()); err == nil {
			t.Errorf("%s: overwritten", name)
		}
		if now, err := os.ReadFile(path); err != nil || string(now) != body {
			t.Errorf("%s: changed, err %v", name, err)
		}
	}
	if _, err := Load(filepath.Join(dir, "nothere")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
	if _, err := Load(dir); err == nil {
		t.Error("a folder: accepted")
	}
}

func TestLoadMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "login")
	if err := Save(context.Background(), path, rightHash()); err != nil {
		t.Fatal(err)
	}
	for mode, ok := range map[os.FileMode]bool{0o600: true, 0o400: true, 0o640: true, 0o644: false, 0o604: false, 0o602: false, 0o666: false} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		_, err := Load(path)
		if (err == nil) != ok {
			t.Errorf("mode %04o: %v", mode, err)
		}
		if !ok && !strings.Contains(err.Error(), "chmod 600") {
			t.Errorf("mode %04o: no advice in %v", mode, err)
		}
	}
}

func TestSessions(t *testing.T) {
	a, c := newAuth()
	one := login(t, a)
	c.add(time.Hour)
	two := login(t, a)
	if one == two || len(one) != 43 {
		t.Fatalf("sessions of %d and %d characters, same %t", len(one), len(two), one == two)
	}
	for _, s := range []string{"", "x", one + "x", strings.ToLower(one)} {
		if a.Valid(s) {
			t.Error("a made-up session is valid")
		}
	}
	if !a.Valid(one) || !a.Valid(two) {
		t.Fatal("a new session is not valid")
	}
	for key := range a.sessions {
		if string(key[:]) == one || string(key[:]) == two {
			t.Error("a session is kept as it is")
		}
	}
	a.Logout(two)
	a.Logout("never there")
	if a.Valid(two) || !a.Valid(one) {
		t.Error("logging out must end that session and no other")
	}
	c.add(SessionLife - time.Hour - time.Second)
	if !a.Valid(one) {
		t.Error("ended before its 30 days")
	}
	c.add(time.Second)
	if a.Valid(one) {
		t.Error("valid after 30 days")
	}
	login(t, a)
	if len(a.sessions) != 1 {
		t.Errorf("%d sessions kept, want only the new one", len(a.sessions))
	}
}

func TestOpenSession(t *testing.T) {
	a, c := newAuth()
	one, two := login(t, a), login(t, a)
	if _, ok := a.Open("never there"); ok {
		t.Error("a made-up session is open")
	}
	first, ok1 := a.Open(one)
	second, ok2 := a.Open(two)
	if !ok1 || !ok2 {
		t.Fatal("a new session is not open")
	}
	a.Logout(one)
	if first.Err() == nil || second.Err() != nil {
		t.Errorf("after logging one out: %v and %v", first.Err(), second.Err())
	}
	if _, ok := a.Open(one); ok {
		t.Error("open after logging out")
	}
	c.add(SessionLife)
	if _, ok := a.Open(two); ok {
		t.Error("open after 30 days")
	}
	login(t, a) // clears away what is over
	if second.Err() == nil {
		t.Error("the context of a session that is gone never ends")
	}
}

func TestSlowingDown(t *testing.T) {
	a, c := newAuth()
	open := login(t, a)
	for range 5 {
		wrong(t, a)
	}
	for _, seconds := range []time.Duration{1, 2, 4, 8, 16, 30, 30} {
		wait := seconds * time.Second
		waits(t, a, "wrong", wait)
		// Not even the right password is looked at, and asking does not add to the wait.
		waits(t, a, right, wait)
		if !a.Valid(open) {
			t.Fatal("a browser that is logged in was logged out")
		}
		c.add(wait - time.Millisecond)
		waits(t, a, right, time.Millisecond)
		c.add(time.Millisecond)
		wrong(t, a)
	}
	c.add(30 * time.Second)
	login(t, a)
	// The count starts again.
	for range 4 {
		wrong(t, a)
	}
	login(t, a)
}

// Many tries at once must not get around the limit of five.
func TestSlowingDownTogether(t *testing.T) {
	a, _ := newAuth()
	var wg sync.WaitGroup
	var mu sync.Mutex
	checked, refused := 0, 0
	for range 50 {
		wg.Go(func() {
			_, err := a.Login(context.Background(), "wrong")
			mu.Lock()
			defer mu.Unlock()
			if errors.Is(err, ErrWrongPassword) {
				checked++
			} else if w := (*WaitError)(nil); errors.As(err, &w) {
				refused++
			}
		})
	}
	wg.Wait()
	if checked != 5 || refused != 45 {
		t.Errorf("%d checked and %d refused, want 5 and 45", checked, refused)
	}
}

func TestLoginGivesUp(t *testing.T) {
	a, _ := newAuth()
	a.checking <- struct{}{} // another password is being checked
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := a.Login(ctx, right); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestSaveStopped(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "login")
	ctx, stop := context.WithCancel(context.Background())
	stop()
	if err := Save(ctx, path, rightHash()); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("files left: %v, %v", left, err)
	}
	// The password of before stays.
	if err := Save(context.Background(), path, rightHash()); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	if err := Save(ctx, path, Hash{rounds: rounds, salt: make([]byte, saltLen), key: make([]byte, keyLen)}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	after, _ := os.ReadFile(path)
	if left, _ := os.ReadDir(dir); len(left) != 1 || string(before) != string(after) {
		t.Errorf("files left: %v, same password: %v", left, string(before) == string(after))
	}
}
