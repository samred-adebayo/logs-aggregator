package main

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/webauth"
)

const testPassword = "Madeup4TestsOnly"

func savePassword(t *testing.T, path string) {
	t.Helper()
	h, err := webauth.HashPassword(testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if err := webauth.Save(context.Background(), path, h); err != nil {
		t.Fatal(err)
	}
}

// typing answers the prompts of `hub password`, one after another.
func typing(answers ...any) (ask func(string) (string, error), asked *int) {
	asked = new(int)
	return func(string) (string, error) {
		*asked++
		if *asked > len(answers) {
			return "", errors.New("asked too often")
		}
		if err, ok := answers[*asked-1].(error); ok {
			return "", err
		}
		return answers[*asked-1].(string), nil
	}, asked
}

func TestPasswordCommand(t *testing.T) {
	path := filepath.Join(t.TempDir(), "login")
	for _, c := range []struct {
		answers []any
		code    int
		want    string
	}{
		{[]any{"tooshort"}, 1, "at least 12"},
		{[]any{testPassword, testPassword + "x"}, 1, "differ"},
		{[]any{errors.New("stopped")}, 1, "stopped"},
		{[]any{testPassword, errors.New("stopped")}, 1, "stopped"},
		{[]any{testPassword, testPassword}, 0, "saved"},
		{[]any{testPassword + "new", testPassword + "new"}, 0, "saved"}, // replaces it
	} {
		var errb safeBuf
		ask, asked := typing(c.answers...)
		code := runPassword(context.Background(), []string{"-password-file", path}, &errb, ask)
		s := errb.String()
		if code != c.code || *asked != len(c.answers) || !strings.Contains(s, c.want) || strings.Count(s, "\n") != 1 {
			t.Errorf("want %q: code = %d, asked %d times, stderr = %q", c.want, code, *asked, s)
		}
		if strings.Contains(s, testPassword) || strings.Contains(s, "tooshort") {
			t.Errorf("want %q: the password is in the output", c.want)
		}
		if _, err := os.Stat(path); (err == nil) != (code == 0) {
			t.Errorf("want %q: file: %v", c.want, err)
		}
	}
	if _, err := webauth.Load(path); err != nil {
		t.Error(err)
	}
}

func TestPasswordCommandRefuses(t *testing.T) {
	other := filepath.Join(t.TempDir(), "hub.pem")
	if err := os.WriteFile(other, []byte("a key"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args []string
		code int
	}{
		{nil, 2},
		{[]string{"-password-file", other, testPassword}, 2},
		{[]string{testPassword}, 2},
		{[]string{"-password=" + testPassword}, 2},
		{[]string{"-password-file", other}, 1}, // not a password file, so it is kept
	} {
		var errb safeBuf
		ask, asked := typing(testPassword, testPassword)
		if code := runPassword(context.Background(), c.args, &errb, ask); code != c.code || *asked != 0 {
			t.Errorf("%d args: code = %d, asked %d times", len(c.args), code, *asked)
		}
		if strings.Contains(errb.String(), testPassword) {
			t.Errorf("%d args: an argument is quoted", len(c.args))
		}
	}
	if b, err := os.ReadFile(other); err != nil || string(b) != "a key" {
		t.Errorf("the other file changed: %v", err)
	}
	// Its input here is not a terminal.
	in, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	if _, err := askHidden(context.Background(), in, io.Discard, ""); err == nil || !strings.Contains(err.Error(), "terminal") {
		t.Errorf("not a terminal: %v", err)
	}
}

// Ctrl-C after the second prompt, while the hash is made or saved.
func TestPasswordStoppedWhileSaving(t *testing.T) {
	dir := t.TempDir()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	asked := 0
	var errb safeBuf
	code := runPassword(ctx, []string{"-password-file", filepath.Join(dir, "login")}, &errb, func(string) (string, error) {
		if asked++; asked == 2 {
			stop()
		}
		return testPassword, nil
	})
	if s := errb.String(); code != 1 || s != "hub password: stopped; nothing was saved\n" {
		t.Errorf("code = %d, stderr = %q", code, s)
	}
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Errorf("files left: %v, %v", left, err)
	}
}

// slowTerminal is one whose read takes a while to switch the echo off.
type slowTerminal struct {
	echoOff atomic.Bool
	begin   time.Duration
	reads   atomic.Int32
}

func (s *slowTerminal) readHidden() ([]byte, error) {
	s.reads.Add(1)
	time.Sleep(s.begin)
	s.echoOff.Store(true)
	select {} // nobody types
}
func (s *slowTerminal) changed() bool  { return s.echoOff.Load() }
func (s *slowTerminal) restore() error { s.echoOff.Store(false); return nil }

func TestStopLeavesTheEchoOn(t *testing.T) {
	// Ctrl-C when the prompt is there, but the echo is not off yet.
	term := &slowTerminal{begin: 100 * time.Millisecond}
	ctx, stop := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer stop()
	if _, err := askTerminal(ctx, term, io.Discard, ""); !errors.Is(err, errStopped) {
		t.Errorf("err = %v", err)
	}
	time.Sleep(200 * time.Millisecond) // a read that is late would switch it off now
	if term.echoOff.Load() {
		t.Error("the terminal still hides what is typed")
	}
	// And before the prompt: then the terminal is not touched at all.
	term = &slowTerminal{}
	if _, err := askTerminal(ctx, term, io.Discard, ""); !errors.Is(err, errStopped) || term.reads.Load() != 0 {
		t.Errorf("err = %v after %d reads", err, term.reads.Load())
	}
}

func TestWebAnywhereWithPassword(t *testing.T) {
	path := filepath.Join(t.TempDir(), "login")
	savePassword(t, path)
	var out, errb safeBuf
	_, cancel, codes := startHub(t, tempDB(t), &out, &errb, "-web", "0.0.0.0:0", "-password-file", path)
	if s := errb.String(); !strings.HasSuffix(s, "\nhub: login is on: the page asks for the password in "+path+"\n") {
		t.Errorf("start message = %q", s)
	}
	web := webAddr(t, &errb)
	resp, err := http.Get("http://127.0.0.1:" + web[strings.LastIndex(web, ":")+1:] + "/api/containers")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 {
		t.Errorf("without a session: %d", resp.StatusCode)
	}
	cancel()
	if code := <-codes; code != 0 {
		t.Errorf("code = %d, stderr = %q", code, errb.String())
	}
}

// TestNoSecretLeaks runs the real program through logins that work and fail,
// and then looks for the password, its hash and the sessions in everything the
// program wrote or showed: its output, its answers, its files and what `ps`
// says about it.
func TestNoSecretLeaks(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "hub")
	if out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	dir, login := t.TempDir(), filepath.Join(t.TempDir(), "login")
	savePassword(t, login)
	line, err := os.ReadFile(login)
	if err != nil {
		t.Fatal(err)
	}
	const wrong = "Wr0ngMadeupPassword"
	parts := strings.Split(strings.TrimSpace(string(line)), "$")
	secrets := map[string]string{
		"password": testPassword, "password in base64": base64.StdEncoding.EncodeToString([]byte(testPassword))[:20],
		"wrong password": wrong, "salt": parts[2], "hash": parts[3],
	}
	places := map[string]string{}

	start := func(name string, args ...string) (stop func(), base string) {
		t.Helper()
		var errb, outb safeBuf
		cmd := exec.Command(bin, append([]string{"-addr", "127.0.0.1:0", "-web", "127.0.0.1:0", "-db", filepath.Join(dir, "logs.db")}, args...)...)
		cmd.Dir, cmd.Stdout, cmd.Stderr = dir, &outb, &errb
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		exited := make(chan struct{})
		go func() { cmd.Wait(); close(exited) }()
		t.Cleanup(func() { cmd.Process.Kill(); <-exited })
		for deadline := time.Now().Add(10 * time.Second); strings.Count(errb.String(), "\n") < 2; time.Sleep(5 * time.Millisecond) {
			select {
			case <-exited:
				places[name+" output"] = outb.String() + errb.String()
				return func() {}, ""
			default:
			}
			if time.Now().After(deadline) {
				t.Fatal("hub never started")
			}
		}
		ps, err := exec.Command("ps", "eww", "-p", fmt.Sprint(cmd.Process.Pid)).CombinedOutput()
		if err != nil || !strings.Contains(string(ps), "-password-file") {
			t.Fatalf("ps: %v, %s", err, ps)
		}
		places[name+" ps"] = string(ps)
		return func() {
			cmd.Process.Signal(os.Interrupt)
			<-exited
			places[name+" output"] = outb.String() + errb.String()
		}, "http://" + webAddr(t, &errb)
	}

	stop, base := start("hub", "-password-file", login)
	if base == "" {
		t.Fatalf("hub stopped: %s", places["hub output"])
	}
	n := 0
	ask := func(method, path, body, contentType, cookie, origin string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(method, base+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		for k, v := range map[string]string{"Content-Type": contentType, "Cookie": cookie, "Origin": origin} {
			if v != "" {
				req.Header.Set(k, v)
			}
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		got, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		session := ""
		for _, c := range resp.Cookies() {
			session = c.Value
		}
		// The one place where the session belongs.
		resp.Header.Del("Set-Cookie")
		n++
		places[fmt.Sprintf("answer %d, %s %s", n, method, path)] = fmt.Sprint(resp.Header, string(got))
		return resp.StatusCode, session
	}
	const js = "application/json"
	body := func(p string) string { return `{"password":"` + p + `"}` }
	code, session := ask("POST", "/api/login", body(testPassword), js, "", "")
	if code != 200 || session == "" {
		t.Fatalf("login: %d", code)
	}
	secrets["session"] = session
	cookie := "logs_aggregator_session=" + session
	for _, c := range []struct {
		method, path, body, contentType, cookie, origin string
		want                                            int
	}{
		{"GET", "/api/session", "", "", cookie, "", 200},
		{"GET", "/api/lines?container=x", "", "", cookie, "", 200},
		{"GET", "/api/nope", "", "", cookie, "", 404},
		{"POST", "/api/login", body(testPassword), "text/plain", "", "", 415},
		{"POST", "/api/login", body(testPassword)[:20], js, "", "", 400},
		{"POST", "/api/login", `{"password":["` + testPassword + `"]}`, js, "", "", 400},
		{"POST", "/api/login", body(testPassword + strings.Repeat("x", 9000)), js, "", "", 413},
		{"POST", "/api/login", body(testPassword), js, "", "http://evil.example", 403},
		{"PUT", "/api/login", body(testPassword), js, "", "", 405},
		{"POST", "/api/containers", body(testPassword), js, cookie, "", 405},
		{"POST", "/api/login", body(wrong), js, "", "", 401},
		{"POST", "/api/login", body(wrong), js, "", "", 401},
		{"POST", "/api/login", body(wrong), js, "", "", 401},
		{"POST", "/api/login", body(wrong), js, "", "", 401},
		{"POST", "/api/login", body(wrong), js, "", "", 401},
		{"POST", "/api/login", body(testPassword), js, "", "", 429},
		{"POST", "/api/logout", "", "", cookie, "", 200},
		{"GET", "/api/containers", "", "", cookie, "", 401},
	} {
		if code, _ := ask(c.method, c.path, c.body, c.contentType, c.cookie, c.origin); code != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, code, c.want)
		}
	}
	// While it runs, so that the files SQLite removes at the end are read too.
	readFiles := func(when string) {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(path)
			places[when+" file "+filepath.Base(path)] = string(b)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	readFiles("running")
	stop()
	readFiles("stopped")

	// Password files that stop the hub at start.
	for name, change := range map[string]func(path string) error{
		"damaged": func(p string) error { return os.WriteFile(p, line[:len(line)-4], 0o600) },
		"plain":   func(p string) error { return os.WriteFile(p, []byte(testPassword), 0o600) },
		"open":    func(p string) error { return errors.Join(os.WriteFile(p, line, 0o600), os.Chmod(p, 0o644)) },
	} {
		path := filepath.Join(t.TempDir(), "login")
		if err := change(path); err != nil {
			t.Fatal(err)
		}
		if _, base := start(name, "-password-file", path); base != "" {
			t.Errorf("%s: the hub started", name)
		}
	}

	if len(places) < 25 {
		t.Errorf("looked in only %d places", len(places))
	}
	for where, text := range places {
		for what, secret := range secrets {
			if strings.Contains(text, secret) {
				t.Errorf("the %s is in: %s", what, where)
			}
		}
	}
}
