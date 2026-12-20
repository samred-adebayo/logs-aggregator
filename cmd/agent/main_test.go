package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/enroll"
	"github.com/samred-adebayo/logs-aggregator/internal/hub"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
	"github.com/samred-adebayo/logs-aggregator/internal/store"
)

type fakeSource struct {
	r      io.ReadCloser
	err    error
	ids    []string
	runErr error
	// stopped is what Stopped returns.
	stopped []string

	// readers and names, when set, give each container id its own stream and name.
	readers map[string]io.ReadCloser
	names   map[string]string

	daemonName  string
	daemonErr   error
	daemonCalls atomic.Int32

	nameCalls atomic.Int32
	logsCalls atomic.Int32
}

func (f *fakeSource) Running(ctx context.Context) ([]string, error) { return f.ids, f.runErr }

func (f *fakeSource) Stopped(ctx context.Context) ([]string, error) { return f.stopped, nil }

func (f *fakeSource) Starts(ctx context.Context) (<-chan string, <-chan error) {
	return make(chan string), make(chan error, 1)
}

func (f *fakeSource) Inspect(ctx context.Context, container string) (logline.ContainerInfo, error) {
	f.nameCalls.Add(1)
	name := "web"
	if n, ok := f.names[container]; ok {
		name = n
	}
	return logline.ContainerInfo{Name: name, ID: "id-" + container, Image: "img:1", ComposeProject: "proj", ComposeService: "svc"}, nil
}

func (f *fakeSource) DaemonName(ctx context.Context) (string, error) {
	f.daemonCalls.Add(1)
	return f.daemonName, f.daemonErr
}

func (f *fakeSource) Logs(ctx context.Context, container string, since time.Time) (io.ReadCloser, error) {
	f.logsCalls.Add(1)
	if r, ok := f.readers[container]; ok {
		return r, f.err
	}
	return f.r, f.err
}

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

func frame(stream byte, payload string) []byte {
	h := make([]byte, 8)
	h[0] = stream
	binary.BigEndian.PutUint32(h[4:], uint32(len(payload)))
	return append(h, payload...)
}

func TestRun(t *testing.T) {
	t.Run("no args", func(t *testing.T) {
		pr, pw := io.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var out safeBuf
		var errb bytes.Buffer
		codes := make(chan int, 1)
		go func() { codes <- run(ctx, nil, &fakeSource{r: pr, ids: []string{"c1"}}, &out, &errb) }()
		pw.Write(frame(1, "2026-12-06T14:50:39.529588123Z hi\n"))
		want := "2026-12-06T14:50:39.529588123Z web [stdout] hi\n"
		deadline := time.Now().Add(2 * time.Second)
		for !strings.Contains(out.String(), want) && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		cancel()
		select {
		case code := <-codes:
			if code != 0 {
				t.Errorf("code = %d", code)
			}
		case <-time.After(time.Second):
			t.Fatal("run did not return within 1s")
		}
		if !strings.Contains(out.String(), want) {
			t.Errorf("stdout = %q", out.String())
		}
	})
	t.Run("watch cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		var out, errb bytes.Buffer
		codes := make(chan int, 1)
		go func() { codes <- run(ctx, nil, &fakeSource{}, &out, &errb) }()
		time.Sleep(20 * time.Millisecond)
		cancel()
		select {
		case code := <-codes:
			if code != 0 {
				t.Errorf("code = %d", code)
			}
		case <-time.After(time.Second):
			t.Fatal("run did not return within 1s")
		}
		if errb.Len() != 0 {
			t.Errorf("stderr = %q", errb.String())
		}
	})
	t.Run("Running error", func(t *testing.T) {
		var out, errb bytes.Buffer
		src := &fakeSource{runErr: errors.New("daemon gone")}
		if code := run(context.Background(), nil, src, &out, &errb); code != 1 {
			t.Errorf("code = %d", code)
		}
		if s := errb.String(); !strings.HasPrefix(s, "agent: ") || strings.Count(s, "\n") != 1 {
			t.Errorf("stderr = %q", s)
		}
	})
	t.Run("two args", func(t *testing.T) {
		var out, errb bytes.Buffer
		if code := run(context.Background(), []string{"a", "b"}, &fakeSource{}, &out, &errb); code != 2 {
			t.Errorf("code = %d", code)
		}
	})
	t.Run("source error", func(t *testing.T) {
		var out, errb bytes.Buffer
		src := &fakeSource{err: errors.New("No such container: nope")}
		if code := run(context.Background(), []string{"nope"}, src, &out, &errb); code != 1 {
			t.Errorf("code = %d", code)
		}
		s := errb.String()
		if !strings.HasPrefix(s, "agent: ") || !strings.Contains(s, `"nope"`) ||
			strings.Count(s, "\n") != 1 || strings.Contains(s, "goroutine") || strings.Contains(s, "panic") {
			t.Errorf("stderr = %q", s)
		}
	})
	t.Run("stream ends", func(t *testing.T) {
		var out, errb bytes.Buffer
		src := &fakeSource{r: io.NopCloser(bytes.NewReader(frame(1, "2026-12-06T14:50:39.529588123Z hi\n")))}
		if code := run(context.Background(), []string{"c1"}, src, &out, &errb); code != 0 {
			t.Errorf("code = %d", code)
		}
		if want := "2026-12-06T14:50:39.529588123Z web [stdout] hi\ncontainer \"c1\" stopped\n"; out.String() != want {
			t.Errorf("stdout = %q", out.String())
		}
		if errb.Len() != 0 {
			t.Errorf("stderr = %q", errb.String())
		}
	})
	t.Run("cancel while idle", func(t *testing.T) {
		pr, _ := io.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		var out, errb bytes.Buffer
		codes := make(chan int, 1)
		go func() { codes <- run(ctx, []string{"c1"}, &fakeSource{r: pr}, &out, &errb) }()
		time.Sleep(20 * time.Millisecond)
		cancel()
		select {
		case code := <-codes:
			if code != 0 {
				t.Errorf("code = %d", code)
			}
		case <-time.After(time.Second):
			t.Fatal("run did not return within 1s")
		}
		if errb.Len() != 0 {
			t.Errorf("stderr = %q", errb.String())
		}
	})
	t.Run("hub cancel", func(t *testing.T) {
		addr, _, _ := startHub(t)
		pr, _ := io.Pipe()
		src := &fakeSource{r: pr}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var out, errb safeBuf
		codes := make(chan int, 1)
		go func() { codes <- run(ctx, []string{"-hub", addr, "c1"}, src, &out, &errb) }()
		waitFor(t, func() bool { return src.logsCalls.Load() > 0 })
		cancel()
		select {
		case code := <-codes:
			if code != 0 {
				t.Errorf("code = %d", code)
			}
		case <-time.After(time.Second):
			t.Fatal("run did not return within 1s")
		}
		if want := noResumeLine(addr); errb.String() != want {
			t.Errorf("stderr = %q, want %q", errb.String(), want)
		}
	})
	t.Run("hub not loopback", func(t *testing.T) {
		src := &fakeSource{}
		var out, errb bytes.Buffer
		if code := run(context.Background(), []string{"-hub", "10.0.0.1:7070"}, src, &out, &errb); code != 2 {
			t.Errorf("code = %d", code)
		}
		if strings.Count(errb.String(), "\n") != 1 {
			t.Errorf("stderr = %q", errb.String())
		}
		if src.nameCalls.Load()+src.logsCalls.Load() != 0 {
			t.Error("source used")
		}
	})
	t.Run("bad flag", func(t *testing.T) {
		var out, errb bytes.Buffer
		if code := run(context.Background(), []string{"-nope"}, &fakeSource{}, &out, &errb); code != 2 {
			t.Errorf("code = %d", code)
		}
		if !strings.Contains(errb.String(), "usage:") {
			t.Errorf("stderr = %q", errb.String())
		}
	})
}

type collector struct {
	mu    sync.Mutex
	lines []logline.Line
}

func (c *collector) Send(l logline.Line) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lines = append(c.lines, l)
	return nil
}

func (c *collector) get() []logline.Line {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]logline.Line(nil), c.lines...)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met within 5s")
		}
		time.Sleep(time.Millisecond)
	}
}

func closedAddr(t *testing.T) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	lis.Close()
	return addr
}

// startHub runs a hub on a loopback port and returns its address, a stop
// function and the sink that collects what arrives.
func startHub(t *testing.T) (string, func(), *collector) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	col := &collector{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { hub.Serve(ctx, lis, col, io.Discard); close(done) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	t.Cleanup(stop)
	return lis.Addr().String(), stop, col
}

func TestRunToHub(t *testing.T) {
	addr, _, col := startHub(t)
	stamps := []string{
		"2001-02-03T04:05:06.000000007Z",
		"2026-12-06T14:50:39.529588123Z",
		"2026-12-06T14:50:40.000000001Z",
		"2026-12-06T14:50:41.000000002Z",
		"2026-12-06T14:50:42.000000003Z",
		"2026-12-06T14:50:43.000000004Z",
	}
	type in struct {
		stream byte
		text   string
	}
	ins := []in{{1, "hello"}, {2, "boom"}, {1, "héllo — 日本"}, {1, "\xff\xfe raw"}, {1, ""}, {2, "a\rb"}}
	var data []byte
	for i, x := range ins {
		data = append(data, frame(x.stream, stamps[i]+" "+x.text+"\n")...)
	}
	src := &fakeSource{r: io.NopCloser(bytes.NewReader(data))}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"-hub", addr, "-host", "vps-1", "c1"}, src, &out, &errb); code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, errb.String())
	}
	got := col.get()
	if len(got) != len(ins) {
		t.Fatalf("got %d lines", len(got))
	}
	for i, x := range ins {
		want, _ := time.Parse(time.RFC3339Nano, stamps[i])
		st := logstream.Stdout
		if x.stream == 2 {
			st = logstream.Stderr
		}
		g := got[i]
		if g.Host != "vps-1" || g.ContainerID != "id-c1" || g.Image != "img:1" || g.ComposeProject != "proj" || g.ComposeService != "svc" {
			t.Errorf("line %d attributes = %+v", i, g)
		}
		if !g.Time.Equal(want) || g.Container != "web" || g.Stream != st || g.Text != x.text {
			t.Errorf("line %d = %+v, want time %v stream %v text %q", i, g, want, st, x.text)
		}
	}
	if want := "container \"c1\" stopped\n"; out.String() != want {
		t.Errorf("stdout = %q", out.String())
	}
}

func TestRunHost(t *testing.T) {
	line := frame(1, "2026-12-06T14:50:39.529588123Z hi\n")
	t.Run("flag given", func(t *testing.T) {
		addr, _, col := startHub(t)
		src := &fakeSource{r: io.NopCloser(bytes.NewReader(line)), daemonName: "docker-desktop"}
		var out, errb bytes.Buffer
		if code := run(context.Background(), []string{"-hub", addr, "-host", "vps-1", "c1"}, src, &out, &errb); code != 0 {
			t.Fatalf("code = %d, stderr = %q", code, errb.String())
		}
		got := col.get()
		if len(got) != 1 || got[0].Host != "vps-1" {
			t.Errorf("lines = %+v", got)
		}
		if src.daemonCalls.Load() != 0 {
			t.Errorf("daemonCalls = %d", src.daemonCalls.Load())
		}
	})
	t.Run("daemon name", func(t *testing.T) {
		addr, _, col := startHub(t)
		src := &fakeSource{r: io.NopCloser(bytes.NewReader(line)), daemonName: "docker-desktop"}
		var out, errb bytes.Buffer
		if code := run(context.Background(), []string{"-hub", addr, "c1"}, src, &out, &errb); code != 0 {
			t.Fatalf("code = %d, stderr = %q", code, errb.String())
		}
		got := col.get()
		if len(got) != 1 || got[0].Host != "docker-desktop" {
			t.Errorf("lines = %+v", got)
		}
		if src.daemonCalls.Load() != 1 {
			t.Errorf("daemonCalls = %d", src.daemonCalls.Load())
		}
	})
	t.Run("watch asks once", func(t *testing.T) {
		addr, _, col := startHub(t)
		src := &fakeSource{ids: []string{"a", "b", "c"}, readers: map[string]io.ReadCloser{}, daemonName: "dd"}
		for _, id := range src.ids {
			src.readers[id] = io.NopCloser(bytes.NewReader(line))
		}
		var out, errb safeBuf
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		codes := make(chan int, 1)
		go func() { codes <- run(ctx, []string{"-hub", addr}, src, &out, &errb) }()
		waitFor(t, func() bool { return len(col.get()) >= 3 })
		cancel()
		<-codes
		for _, l := range col.get() {
			if l.Host != "dd" {
				t.Errorf("line = %+v", l)
			}
		}
		if src.daemonCalls.Load() != 1 {
			t.Errorf("daemonCalls = %d", src.daemonCalls.Load())
		}
	})
	t.Run("daemon error", func(t *testing.T) {
		src := &fakeSource{r: io.NopCloser(bytes.NewReader(line)), daemonErr: errors.New("daemon gone")}
		var out, errb bytes.Buffer
		if code := run(context.Background(), []string{"c1"}, src, &out, &errb); code != 1 {
			t.Errorf("code = %d", code)
		}
		if s := errb.String(); !strings.HasPrefix(s, "agent: ") || !strings.Contains(s, "docker system info") || strings.Count(s, "\n") != 1 {
			t.Errorf("stderr = %q", s)
		}
		if src.logsCalls.Load() != 0 {
			t.Errorf("logsCalls = %d", src.logsCalls.Load())
		}
	})
	t.Run("printer output unchanged", func(t *testing.T) {
		src := &fakeSource{r: io.NopCloser(bytes.NewReader(line))}
		var out, errb bytes.Buffer
		if code := run(context.Background(), []string{"-host", "vps-1", "c1"}, src, &out, &errb); code != 0 {
			t.Fatalf("code = %d", code)
		}
		if want := "2026-12-06T14:50:39.529588123Z web [stdout] hi\ncontainer \"c1\" stopped\n"; out.String() != want {
			t.Errorf("stdout = %q", out.String())
		}
	})
}

func TestRunToHubWatch(t *testing.T) {
	addr, _, col := startHub(t)
	const containers, perContainer = 4, 100
	src := &fakeSource{readers: map[string]io.ReadCloser{}, names: map[string]string{}}
	for c := 0; c < containers; c++ {
		id := fmt.Sprint("id", c)
		src.ids = append(src.ids, id)
		src.names[id] = fmt.Sprint("name", c)
		pr, pw := io.Pipe()
		src.readers[id] = pr
		go func() {
			for i := 0; i < perContainer; i++ {
				ts := time.Date(2026, 1, 1, 0, 0, 0, i, time.UTC).Format("2006-01-02T15:04:05.000000000Z")
				if _, err := pw.Write(frame(1, fmt.Sprintf("%s %d\n", ts, i))); err != nil {
					return
				}
			}
		}()
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out, errb safeBuf
	codes := make(chan int, 1)
	go func() { codes <- run(ctx, []string{"-hub", addr}, src, &out, &errb) }()
	waitFor(t, func() bool { return len(col.get()) >= containers*perContainer })
	cancel()
	select {
	case code := <-codes:
		if code != 0 {
			t.Errorf("code = %d, stderr = %q", code, errb.String())
		}
	case <-time.After(2 * time.Second):
		t.Fatal("run did not return")
	}
	next := map[string]int{}
	for _, l := range col.get() {
		if l.Text != fmt.Sprint(next[l.Container]) || l.Time.Nanosecond() != next[l.Container] {
			t.Fatalf("%s: got %q at %v, want %d", l.Container, l.Text, l.Time, next[l.Container])
		}
		next[l.Container]++
	}
	for c := 0; c < containers; c++ {
		if n := next[fmt.Sprint("name", c)]; n != perContainer {
			t.Errorf("name%d: %d lines", c, n)
		}
	}
}

// ---- TLS link and enrolment ----

// tlsHub is a hub with TLS, a real store and a TLS file in one folder. It can
// be stopped and started again on the same files.
type tlsHub struct {
	dir, pem, db string
	addr, fp     string
	st           *store.Store
	errs         *safeBuf
	col          *collector
	toStore      bool // lines go to the store instead of col
	cancel       context.CancelFunc
	done         chan error
}

func startTLSHub(t *testing.T, dir string) *tlsHub {
	t.Helper()
	h := &tlsHub{dir: dir, pem: filepath.Join(dir, "hub.pem"), db: filepath.Join(dir, "t.db"), errs: &safeBuf{}, col: &collector{}}
	h.start(t)
	t.Cleanup(h.stop)
	return h
}

// startTLSStoreHub is startTLSHub with the lines stored in the hub's store file.
func startTLSStoreHub(t *testing.T, dir string) *tlsHub {
	t.Helper()
	h := &tlsHub{dir: dir, pem: filepath.Join(dir, "hub.pem"), db: filepath.Join(dir, "t.db"), errs: &safeBuf{}, col: &collector{}, toStore: true}
	h.start(t)
	t.Cleanup(h.stop)
	return h
}

func (h *tlsHub) start(t *testing.T) {
	t.Helper()
	cert, fp, err := enroll.LoadOrCreateCert(h.pem)
	if err != nil {
		t.Fatal(err)
	}
	if h.st, err = store.Open(h.db); err != nil {
		t.Fatal(err)
	}
	// A restarted hub listens on the address it had, so agents find it again.
	lis := listenAt(t, h.addr)
	h.fp, h.addr = fp, lis.Addr().String()
	var ctx context.Context
	ctx, h.cancel = context.WithCancel(context.Background())
	h.done = make(chan error, 1)
	var sink logline.Sink = h.col
	if h.toStore {
		sink = h.st
	}
	go func() { h.done <- hub.ServeTLS(ctx, lis, cert, h.st, sink, h.errs) }()
}

func (h *tlsHub) stop() {
	if h.cancel != nil {
		h.cancel()
		<-h.done
		h.st.Close()
		h.cancel = nil
	}
}

// token adds a join token that works for an hour and returns it.
func (h *tlsHub) token(t *testing.T) string {
	t.Helper()
	return h.tokenAt(t, time.Now(), time.Now().Add(time.Hour), h.fp)
}

func (h *tlsHub) tokenAt(t *testing.T, created, expires time.Time, fp string) string {
	t.Helper()
	tok, secret, err := enroll.NewToken(fp)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.st.AddToken(context.Background(), enroll.Hash(secret), created, expires); err != nil {
		t.Fatal(err)
	}
	return tok
}

func (h *tlsHub) lines() int { return strings.Count(h.errs.String(), "\n") }

var oneLine = frame(1, "2026-12-06T14:50:39.529588123Z hi\n")

// runAgent runs the agent against a container that holds one line.
func runAgent(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	t.Setenv(tokenEnv, "")
	return runAgentEnv(t, args...)
}

func runAgentEnv(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	src := &fakeSource{r: io.NopCloser(bytes.NewReader(oneLine)), daemonName: "docker-host"}
	var out, errb safeBuf
	done := make(chan int, 1)
	go func() { done <- run(context.Background(), args, src, &out, &errb) }()
	select {
	case code := <-done:
		return code, out.String(), errb.String()
	case <-time.After(15 * time.Second):
		t.Fatal("agent did not return within 15s")
	}
	return 0, "", ""
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEnrollAndRestart(t *testing.T) {
	dir := t.TempDir()
	h := startTLSHub(t, dir)
	kf := filepath.Join(dir, "agent.key")
	tf := writeFile(t, dir, "token", h.token(t)+"\n")
	code, _, errs := runAgent(t, "-hub", h.addr, "-key-file", kf, "-token-file", tf, "-host", "vps-1", "c1")
	if code != 0 || errs != noResumeLine(h.addr) {
		t.Fatalf("first run: code = %d, stderr = %q", code, errs)
	}
	fi, err := os.Stat(kf)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key file: %v, %v", fi, err)
	}
	if got := h.col.get(); len(got) != 1 || got[0].Host != "vps-1" {
		t.Fatalf("lines = %+v", got)
	}

	// Restart both ends. The token file is gone: the key is enough.
	h.stop()
	os.Remove(tf)
	h.start(t)
	code, _, errs = runAgent(t, "-hub", h.addr, "-key-file", kf, "c1")
	if code != 0 || errs != noResumeLine(h.addr) {
		t.Fatalf("second run: code = %d, stderr = %q", code, errs)
	}
	got := h.col.get()
	if len(got) != 2 || got[1].Host != "vps-1" {
		t.Errorf("lines = %+v", got)
	}
}

// noSecrets fails the test when any output holds one of the secrets, or the
// hub's output so far does.
func noSecrets(t *testing.T, h *tlsHub, secrets []string, outs ...string) {
	t.Helper()
	outs = append(outs, h.errs.String())
	for _, s := range secrets {
		if s == "" {
			continue
		}
		for _, o := range outs {
			if strings.Contains(o, s) {
				t.Errorf("output holds a secret: %q", o)
			}
		}
	}
}

// tokenSecrets returns the token text and the secret inside it.
func tokenSecrets(tok string) []string {
	s, _, _ := enroll.ParseToken(tok)
	return []string{tok, s}
}

func TestRefused(t *testing.T) {
	dir := t.TempDir()
	h := startTLSHub(t, dir)
	run1 := func(t *testing.T, name string, tokenText string, extra ...string) (int, string, int) {
		kf := filepath.Join(t.TempDir(), "agent.key")
		args := []string{"-hub", h.addr, "-key-file", kf, "-host", "host-" + name, "c1"}
		if tokenText != "" {
			args = append([]string{"-token-file", writeFile(t, t.TempDir(), "token", tokenText)}, args...)
		}
		before := h.lines()
		code, out, errs := runAgent(t, append(args, extra...)...)
		secrets := tokenSecrets(tokenText)
		if cred, err := enroll.LoadCredential(kf); err == nil {
			secrets = append(secrets, cred.Key)
		}
		noSecrets(t, h, secrets, out, errs)
		return code, errs, h.lines() - before
	}
	check := func(t *testing.T, code int, errs string, hubLines int, want string, wantHub int) {
		t.Helper()
		if code != 1 || strings.Count(errs, "\n") != 1 || !strings.Contains(errs, want) {
			t.Errorf("code = %d, stderr = %q, want a line with %q", code, errs, want)
		}
		if hubLines != wantHub {
			t.Errorf("hub wrote %d lines, want %d: %q", hubLines, wantHub, h.errs.String())
		}
	}
	t.Run("used token", func(t *testing.T) {
		tok := h.token(t)
		if code, errs, _ := run1(t, "used1", tok); code != 0 {
			t.Fatalf("first use: %d %q", code, errs)
		}
		code, errs, n := run1(t, "used2", tok)
		check(t, code, errs, n, "already used", 1)
	})
	t.Run("expired token", func(t *testing.T) {
		now := time.Now()
		code, errs, n := run1(t, "expired", h.tokenAt(t, now.Add(-2*time.Hour), now.Add(-time.Hour), h.fp))
		check(t, code, errs, n, "expired", 1)
	})
	t.Run("unknown token", func(t *testing.T) {
		tok, _, _ := enroll.NewToken(h.fp)
		code, errs, n := run1(t, "unknown", tok)
		check(t, code, errs, n, "not recognised", 1)
	})
	t.Run("wrong key", func(t *testing.T) {
		kf := writeFile(t, t.TempDir(), "agent.key", `{"key":"`+strings.Repeat("A", 43)+`","fingerprint":"`+h.fp+`","host":"ghost"}`)
		before := h.lines()
		code, out, errs := runAgent(t, "-hub", h.addr, "-key-file", kf, "c1")
		check(t, code, errs, h.lines()-before, "refused this agent", 1)
		noSecrets(t, h, []string{strings.Repeat("A", 43)}, out, errs)
	})
	t.Run("revoked agent", func(t *testing.T) {
		kf := filepath.Join(t.TempDir(), "agent.key")
		tok := h.token(t)
		tf := writeFile(t, t.TempDir(), "token", tok)
		if code, _, errs := runAgent(t, "-hub", h.addr, "-key-file", kf, "-token-file", tf, "-host", "to-revoke", "c1"); code != 0 {
			t.Fatalf("enrol: %d %q", code, errs)
		}
		cred, _ := enroll.LoadCredential(kf)
		if err := h.st.RevokeAgent(context.Background(), "to-revoke", time.Now()); err != nil {
			t.Fatal(err)
		}
		before := h.lines()
		code, out, errs := runAgent(t, "-hub", h.addr, "-key-file", kf, "c1")
		check(t, code, errs, h.lines()-before, "revoked", 1)
		noSecrets(t, h, append(tokenSecrets(tok), cred.Key), out, errs)
	})
	t.Run("wrong certificate", func(t *testing.T) {
		tok := h.tokenAt(t, time.Now(), time.Now().Add(time.Hour), strings.Repeat("cd", 32))
		code, errs, n := run1(t, "wrongcert", tok)
		check(t, code, errs, n, "does not match", 0)
	})
	t.Run("plaintext hub", func(t *testing.T) {
		addr, _, _ := startHub(t)
		tok, _, _ := enroll.NewToken(strings.Repeat("ab", 32))
		kf := filepath.Join(t.TempDir(), "agent.key")
		code, out, errs := runAgent(t, "-hub", addr, "-key-file", kf, "-token-file", writeFile(t, t.TempDir(), "token", tok), "-host", "x", "c1")
		if code != 1 || strings.Count(errs, "\n") != 1 {
			t.Errorf("code = %d, stderr = %q", code, errs)
		}
		noSecrets(t, h, tokenSecrets(tok), out, errs)
		if _, err := os.Stat(kf); err == nil {
			t.Error("a key file was written")
		}
	})
}

func TestNonLoopback(t *testing.T) {
	dir := t.TempDir()
	h := startTLSHub(t, dir)
	_, port, _ := net.SplitHostPort(h.addr)
	kf := filepath.Join(dir, "agent.key")
	tf := writeFile(t, dir, "token", h.token(t))
	code, _, errs := runAgent(t, "-hub", "0.0.0.0:"+port, "-key-file", kf, "-token-file", tf, "-host", "vps-1", "c1")
	if code != 0 || errs != noResumeLine("0.0.0.0:"+port) {
		t.Fatalf("code = %d, stderr = %q", code, errs)
	}
	if got := h.col.get(); len(got) != 1 {
		t.Errorf("lines = %+v", got)
	}
	// Without the flags the same address is refused.
	if code, _, errs := runAgent(t, "-hub", "0.0.0.0:"+port, "c1"); code != 2 || strings.Count(errs, "\n") != 1 {
		t.Errorf("without -key-file: code = %d, stderr = %q", code, errs)
	}
}

func TestVersion(t *testing.T) {
	var out, errb safeBuf
	src := &fakeSource{}
	if code := run(context.Background(), []string{"-version"}, src, &out, &errb); code != 0 || out.String() != "logs-aggregator dev\n" || errb.String() != "" {
		t.Errorf("code = %d, stdout = %q, stderr = %q", code, out.String(), errb.String())
	}
	if src.daemonCalls.Load() != 0 {
		t.Error("it asked Docker")
	}
}

func TestFlagErrors(t *testing.T) {
	dir := t.TempDir()
	tf := writeFile(t, dir, "token", "x")
	cases := map[string][]string{
		"key file without hub":        {"-key-file", filepath.Join(dir, "k")},
		"token file without key":      {"-hub", "127.0.0.1:1", "-token-file", tf},
		"no key file and no token":    {"-hub", "127.0.0.1:1", "-key-file", filepath.Join(dir, "k")},
		"missing token file":          {"-hub", "127.0.0.1:1", "-key-file", filepath.Join(dir, "k"), "-token-file", filepath.Join(dir, "none")},
		"token file that is no token": {"-hub", "127.0.0.1:1", "-key-file", filepath.Join(dir, "k"), "-token-file", tf},
	}
	for name, args := range cases {
		code, _, errs := runAgent(t, args...)
		if code != 2 || strings.Count(errs, "\n") != 1 || !strings.HasPrefix(errs, "agent: ") {
			t.Errorf("%s: code = %d, stderr = %q", name, code, errs)
		}
	}
	t.Setenv(tokenEnv, "something")
	if code, _, errs := runAgentEnv(t, "-hub", "127.0.0.1:1"); code != 2 {
		t.Errorf("token variable without key file: code = %d, stderr = %q", code, errs)
	}
}

func TestTokenSources(t *testing.T) {
	dir := t.TempDir()
	h := startTLSHub(t, dir)
	enrol := func(t *testing.T, name string, env string, args ...string) (int, string) {
		t.Helper()
		kf := filepath.Join(t.TempDir(), "agent.key")
		t.Setenv(tokenEnv, env)
		code, _, errs := runAgentEnv(t, append(append([]string{"-hub", h.addr, "-key-file", kf, "-host", name}, args...), "c1")...)
		return code, errs
	}
	t.Run("file", func(t *testing.T) {
		if code, errs := enrol(t, "f", "", "-token-file", writeFile(t, t.TempDir(), "t", h.token(t))); code != 0 {
			t.Errorf("%d %q", code, errs)
		}
	})
	t.Run("trailing newline and spaces", func(t *testing.T) {
		if code, errs := enrol(t, "nl", "", "-token-file", writeFile(t, t.TempDir(), "t", "  "+h.token(t)+" \r\n\n")); code != 0 {
			t.Errorf("%d %q", code, errs)
		}
	})
	t.Run("variable", func(t *testing.T) {
		if code, errs := enrol(t, "v", h.token(t)); code != 0 {
			t.Errorf("%d %q", code, errs)
		}
	})
	t.Run("both: the file wins", func(t *testing.T) {
		if code, errs := enrol(t, "b", "not-a-token", "-token-file", writeFile(t, t.TempDir(), "t", h.token(t))); code != 0 {
			t.Errorf("%d %q", code, errs)
		}
	})
	t.Run("neither", func(t *testing.T) {
		if code, _ := enrol(t, "n", ""); code != 2 {
			t.Errorf("code = %d", code)
		}
	})
	t.Run("a token where a path belongs", func(t *testing.T) {
		tok := h.token(t)
		secret, _, _ := enroll.ParseToken(tok)
		code, errs := enrol(t, "p", "", "-token-file", tok)
		if code != 2 || strings.Contains(errs, secret) || !strings.Contains(errs, "path") {
			t.Errorf("code = %d, stderr = %q", code, errs)
		}
	})
	t.Run("existing key file ignores the token", func(t *testing.T) {
		kf := filepath.Join(t.TempDir(), "agent.key")
		t.Setenv(tokenEnv, "")
		if code, _, errs := runAgentEnv(t, "-hub", h.addr, "-key-file", kf, "-host", "again", "-token-file", writeFile(t, t.TempDir(), "t", h.token(t)), "c1"); code != 0 {
			t.Fatalf("%d %q", code, errs)
		}
		src := &fakeSource{r: io.NopCloser(bytes.NewReader(oneLine)), daemonName: "docker-host"}
		var out, errb safeBuf
		if code := run(context.Background(), []string{"-hub", h.addr, "-key-file", kf, "-token-file", "/nonexistent/token", "c1"}, src, &out, &errb); code != 0 {
			t.Errorf("code = %d, stderr = %q", code, errb.String())
		}
		if src.daemonCalls.Load() != 0 {
			t.Error("asked Docker for the host name of an enrolled agent")
		}
		if code, _, errs := runAgentEnv(t, "-hub", h.addr, "-key-file", kf, "-host", "different", "c1"); code != 2 || strings.Count(errs, "\n") != 1 {
			t.Errorf("different -host: code = %d, stderr = %q", code, errs)
		}
	})
	t.Run("bad key file folder keeps the token", func(t *testing.T) {
		tok := h.token(t)
		tf := writeFile(t, t.TempDir(), "t", tok)
		t.Setenv(tokenEnv, "")
		if code, _, errs := runAgentEnv(t, "-hub", h.addr, "-key-file", filepath.Join(t.TempDir(), "no", "such", "k"), "-token-file", tf, "-host", "x", "c1"); code != 1 {
			t.Errorf("code = %d, stderr = %q", code, errs)
		}
		if code, errs := enrol(t, "afterwards", "", "-token-file", tf); code != 0 {
			t.Errorf("the token was spent: %d %q", code, errs)
		}
	})
	t.Run("damaged key file", func(t *testing.T) {
		kf := writeFile(t, t.TempDir(), "agent.key", "garbage")
		t.Setenv(tokenEnv, "")
		code, _, errs := runAgentEnv(t, "-hub", h.addr, "-key-file", kf, "-token-file", writeFile(t, t.TempDir(), "t", h.token(t)), "-host", "x", "c1")
		if b, _ := os.ReadFile(kf); code != 1 || string(b) != "garbage" || strings.Count(errs, "\n") != 1 {
			t.Errorf("code = %d, stderr = %q, file = %q", code, errs, b)
		}
	})
}

func TestStoreHoldsOnlyHashes(t *testing.T) {
	dir := t.TempDir()
	h := startTLSHub(t, dir)
	tok := h.token(t)
	secret, _, _ := enroll.ParseToken(tok)
	kf := filepath.Join(dir, "agent.key")
	code, _, errs := runAgent(t, "-hub", h.addr, "-key-file", kf, "-token-file", writeFile(t, dir, "token", tok), "-host", "vps-1", "c1")
	if code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, errs)
	}
	cred, err := enroll.LoadCredential(kf)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{h.db, h.db + "-wal", h.pem} {
		b, err := os.ReadFile(f)
		if err != nil {
			if f == h.db+"-wal" {
				continue
			}
			t.Fatal(err)
		}
		for name, secretText := range map[string]string{"token secret": secret, "agent key": cred.Key} {
			if bytes.Contains(b, []byte(secretText)) {
				t.Errorf("%s holds the %s", filepath.Base(f), name)
			}
		}
	}
	if b, _ := os.ReadFile(h.db + "-wal"); len(b) == 0 {
		t.Log("no -wal content to search; the store file was searched")
	}
}

func TestNoSecretsInOutput(t *testing.T) {
	dir := t.TempDir()
	h := startTLSHub(t, dir)
	var all []string
	var secrets []string
	collect := func(code int, out, errs string) { all = append(all, out, errs) }

	good := h.token(t)
	gs, _, _ := enroll.ParseToken(good)
	secrets = append(secrets, good, gs)
	kf := filepath.Join(dir, "agent.key")
	tf := writeFile(t, dir, "token", good)
	collect(runAgent(t, "-hub", h.addr, "-key-file", kf, "-token-file", tf, "-host", "vps-1", "c1"))
	cred, _ := enroll.LoadCredential(kf)
	secrets = append(secrets, cred.Key)
	collect(runAgent(t, "-hub", h.addr, "-key-file", kf, "c1")) // reconnect

	collect(runAgent(t, "-hub", h.addr, "-key-file", filepath.Join(dir, "k2"), "-token-file", tf, "-host", "vps-2", "c1")) // used
	bad := "lagg1." + strings.Repeat("S", 43) + ".short"
	secrets = append(secrets, bad, strings.Repeat("S", 43))
	collect(runAgent(t, "-hub", h.addr, "-key-file", filepath.Join(dir, "k3"), "-token-file", writeFile(t, dir, "bad", bad), "-host", "vps-3", "c1"))
	collect(runAgent(t, "-hub", h.addr, "-key-file", filepath.Join(dir, "k4"), "-token-file", bad, "c1"))
	t.Setenv(tokenEnv, "")
	t.Setenv(tokenEnv, bad)
	collect(runAgentEnv(t, "-hub", h.addr, "-key-file", filepath.Join(dir, "k5"), "c1"))
	fresh := h.token(t)
	fs, _, _ := enroll.ParseToken(fresh)
	secrets = append(secrets, fresh, fs)
	collect(runAgent(t, "-hub", h.addr, "-key-file", filepath.Join(dir, "k6"), "-token-file", fresh, "c1")) // token where a path belongs
	wrongKey := strings.Repeat("W", 43)
	secrets = append(secrets, wrongKey)
	collect(runAgent(t, "-hub", h.addr, "-key-file", writeFile(t, dir, "k7", `{"key":"`+wrongKey+`","fingerprint":"`+h.fp+`","host":"x"}`), "c1"))
	collect(runAgent(t, "-hub", h.addr, "-key-file", writeFile(t, dir, "k8", "damaged "+wrongKey), "c1"))

	// An outage of a running agent: its lost and back messages.
	kfo := enrolledAgent(t, h, "outage-host")
	credo, _ := enroll.LoadCredential(kfo)
	secrets = append(secrets, credo.Key)
	osrc := newHist("c1")
	olog := osrc.log("c1")
	olog.write(hline(0))
	before := len(h.col.get())
	ro := startRun(t, osrc, "-hub", h.addr, "-key-file", kfo)
	waitLong(t, "the first line", func() bool { return len(h.col.get()) == before+1 })
	h.stop()
	olog.write(hline(1))
	waitLong(t, "the lost message", func() bool { return strings.Contains(ro.errb.String(), "lost connection") })
	h.start(t)
	waitLong(t, "the back message", func() bool { return strings.Contains(ro.errb.String(), "is back") })
	// A refusal on reconnect: revoked while the hub is away.
	h.stop()
	olog.write(hline(2))
	st, err := store.Open(h.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RevokeAgent(context.Background(), "outage-host", time.Now()); err != nil {
		t.Fatal(err)
	}
	st.Close()
	h.start(t)
	if code := ro.wait(t, 30*time.Second); code != 1 {
		t.Errorf("revoked agent: code = %d", code)
	}
	all = append(all, ro.out.String(), ro.errb.String())
	// The hub's sink has no Latest, so the agent said once that it reads from
	// the start. That message is among the texts checked below.
	if n := strings.Count(ro.errb.String(), "cannot say where to resume (Unimplemented)"); n != 1 {
		t.Errorf("the agent wrote the resume fallback message %d times: %q", n, ro.errb.String())
	}

	// A wrong certificate with a saved key.
	badfp := enroll.Credential{Key: credo.Key, Fingerprint: strings.Repeat("cd", 32), Host: "outage-host"}
	kfw := filepath.Join(dir, "wrongcert.key")
	if err := enroll.SaveCredential(kfw, badfp); err != nil {
		t.Fatal(err)
	}
	osrcw := newHist("c1")
	osrcw.log("c1").write(hline(0))
	rw := startRun(t, osrcw, "-hub", h.addr, "-key-file", kfw)
	if code := rw.wait(t, 30*time.Second); code != 1 {
		t.Errorf("wrong certificate: code = %d, stderr = %q", code, rw.errb.String())
	}
	all = append(all, rw.out.String(), rw.errb.String())

	// A dropped line: its text must not appear anywhere.
	kfd := enrolledAgent(t, h, "drop-host")
	credd, _ := enroll.LoadCredential(kfd)
	dropText := "DROPPED-" + strings.Repeat("secret-line-text ", 300000)
	secrets = append(secrets, credd.Key, "DROPPED-", "secret-line-text")
	dsrc := newHist("c1")
	dlogc := dsrc.log("c1")
	dlogc.write(frame(1, stamp(0)+" "+dropText+"\n"))
	dlogc.write(hline(1))
	before = len(h.col.get())
	rd := startRun(t, dsrc, "-hub", h.addr, "-key-file", kfd)
	waitLong(t, "the good line", func() bool { return len(h.col.get()) == before+1 })
	waitLong(t, "the dropped message", func() bool { return strings.Contains(rd.errb.String(), "dropped a line") })
	rd.stop(t)
	all = append(all, rd.out.String(), rd.errb.String())
	all = append(all, h.errs.String())

	for _, text := range all {
		for _, s := range secrets {
			if strings.Contains(text, s) {
				t.Errorf("output holds a secret: %q", text)
			}
		}
	}
}

// ---- Hub away, resend, repeats (ADR 0035) ----

// listenAt listens on addr, trying again for a few seconds because a stopped
// hub's port may take a moment to free. An empty addr picks a free port.
func listenAt(t *testing.T, addr string) net.Listener {
	t.Helper()
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	var lis net.Listener
	var err error
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if lis, err = net.Listen("tcp", addr); err == nil {
			return lis
		}
	}
	t.Fatal(err)
	return nil
}

// waitLong polls until cond holds, for up to 30 seconds.
func waitLong(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

// dlog is one container's log as Docker keeps it: every reader starts at the
// first line, and sees lines written later.
type dlog struct {
	mu    sync.Mutex
	cond  *sync.Cond
	data  []byte
	ended bool
}

func newDlog() *dlog {
	l := &dlog{}
	l.cond = sync.NewCond(&l.mu)
	return l
}

func (l *dlog) write(b []byte) {
	l.mu.Lock()
	l.data = append(l.data, b...)
	l.cond.Broadcast()
	l.mu.Unlock()
}

// end makes readers return EOF once they have read everything: the container
// stopped.
func (l *dlog) end() {
	l.mu.Lock()
	l.ended = true
	l.cond.Broadcast()
	l.mu.Unlock()
}

type dreader struct {
	l      *dlog
	off    int
	closed bool
}

func (r *dreader) Read(p []byte) (int, error) {
	r.l.mu.Lock()
	defer r.l.mu.Unlock()
	for r.off >= len(r.l.data) && !r.l.ended && !r.closed {
		r.l.cond.Wait()
	}
	if r.closed {
		return 0, io.ErrClosedPipe
	}
	if r.off >= len(r.l.data) {
		return 0, io.EOF
	}
	n := copy(p, r.l.data[r.off:])
	r.off += n
	return n, nil
}

func (r *dreader) Close() error {
	r.l.mu.Lock()
	r.closed = true
	r.l.cond.Broadcast()
	r.l.mu.Unlock()
	return nil
}

// histSource is a Docker that remembers each container's log, so a restarted
// agent reads everything again, as it does from the real one.
type histSource struct {
	mu      sync.Mutex
	logs    map[string]*dlog
	names   map[string]string // container id -> name; default "web"
	ids     []string          // running at start
	stopped []string          // stopped at start
	starts  chan string
	// sinces records the since time of each Logs call, per container. With
	// honourSince set, a call with a non-zero since starts at the first line
	// stamped at or after it, as Docker does.
	sinces      map[string][]time.Time
	honourSince bool
}

func newHist(ids ...string) *histSource {
	h := &histSource{logs: map[string]*dlog{}, names: map[string]string{}, ids: ids, starts: make(chan string, 8), sinces: map[string][]time.Time{}}
	for _, id := range ids {
		h.logs[id] = newDlog()
	}
	return h
}

func (h *histSource) log(id string) *dlog {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.logs[id] == nil {
		h.logs[id] = newDlog()
	}
	return h.logs[id]
}

// start adds a container that starts while the agent runs.
func (h *histSource) start(id string) *dlog {
	l := h.log(id)
	h.starts <- id
	return l
}

func (h *histSource) Running(context.Context) ([]string, error) { return h.ids, nil }

func (h *histSource) Stopped(context.Context) ([]string, error) { return h.stopped, nil }

func (h *histSource) Starts(context.Context) (<-chan string, <-chan error) {
	return h.starts, make(chan error, 1)
}

func (h *histSource) Inspect(_ context.Context, id string) (logline.ContainerInfo, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	name := "web"
	if n, ok := h.names[id]; ok {
		name = n
	}
	return logline.ContainerInfo{Name: name, ID: "id-" + id, Image: "img:1"}, nil
}

func (h *histSource) DaemonName(context.Context) (string, error) { return "docker-host", nil }

func (h *histSource) Logs(_ context.Context, id string, since time.Time) (io.ReadCloser, error) {
	h.mu.Lock()
	h.sinces[id] = append(h.sinces[id], since)
	honour := h.honourSince
	h.mu.Unlock()
	l := h.log(id)
	r := &dreader{l: l}
	if honour && !since.IsZero() {
		r.off = l.offsetFrom(since)
	}
	return r, nil
}

// sincesOf returns the since time of each Logs call for id so far.
func (h *histSource) sincesOf(id string) []time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]time.Time(nil), h.sinces[id]...)
}

// offsetFrom returns the offset of the first frame stamped at or after since,
// or the end of the log when there is none. Frames are in time order.
func (l *dlog) offsetFrom(since time.Time) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	for off := 0; off+8 <= len(l.data); {
		n := int(binary.BigEndian.Uint32(l.data[off+4 : off+8]))
		payload := string(l.data[off+8 : min(off+8+n, len(l.data))])
		if stamp, _, ok := strings.Cut(payload, " "); ok {
			if t, err := time.Parse(time.RFC3339Nano, stamp); err == nil && !t.Before(since) {
				return off
			}
		}
		off += 8 + n
	}
	return len(l.data)
}

func stamp(i int) string {
	return time.Date(2026, 12, 6, 14, 0, 0, i*1000, time.UTC).Format("2006-01-02T15:04:05.000000000Z")
}

// hline is line i of a log: its time grows with i.
func hline(i int) []byte { return frame(1, fmt.Sprintf("%s msg %d\n", stamp(i), i)) }

func texts(from, to int) []string {
	var out []string
	for i := from; i < to; i++ {
		out = append(out, fmt.Sprint("msg ", i))
	}
	return out
}

// running is an agent started in the background.
type running struct {
	cancel context.CancelFunc
	code   chan int
	out    *safeBuf
	errb   *safeBuf
}

func startRun(t *testing.T, src source, args ...string) *running {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{cancel: cancel, code: make(chan int, 1), out: &safeBuf{}, errb: &safeBuf{}}
	go func() { r.code <- run(ctx, args, src, r.out, r.errb) }()
	t.Cleanup(func() {
		cancel()
		select {
		case c := <-r.code:
			r.code <- c
		case <-time.After(10 * time.Second):
		}
	})
	return r
}

// returned reports the exit code if the agent has returned.
func (r *running) returned() (int, bool) {
	select {
	case c := <-r.code:
		r.code <- c
		return c, true
	default:
		return 0, false
	}
}

func (r *running) wait(t *testing.T, d time.Duration) int {
	t.Helper()
	select {
	case c := <-r.code:
		r.code <- c
		return c
	case <-time.After(d):
		t.Fatalf("the agent did not return within %v; stderr = %q", d, r.errb.String())
	}
	return -1
}

func (r *running) stop(t *testing.T) int {
	r.cancel()
	return r.wait(t, 10*time.Second)
}

// plainHub is a plaintext hub on a real store file that can be stopped and
// started again on the same file and address.
type plainHub struct {
	db, addr string
	st       *store.Store
	cancel   context.CancelFunc
	done     chan struct{}
}

func newPlainHub(t *testing.T) *plainHub {
	t.Helper()
	h := &plainHub{db: filepath.Join(t.TempDir(), "t.db")}
	h.start(t)
	t.Cleanup(h.stop)
	return h
}

func (h *plainHub) start(t *testing.T) {
	t.Helper()
	var err error
	if h.st, err = store.Open(h.db); err != nil {
		t.Fatal(err)
	}
	lis := listenAt(t, h.addr)
	h.addr = lis.Addr().String()
	var ctx context.Context
	ctx, h.cancel = context.WithCancel(context.Background())
	h.done = make(chan struct{})
	go func() { hub.Serve(ctx, lis, h.st, io.Discard); close(h.done) }()
}

func (h *plainHub) stop() {
	if h.cancel != nil {
		h.cancel()
		<-h.done
		h.st.Close()
		h.cancel = nil
	}
}

// all returns every line of container "web" in the store, oldest first.
func (h *plainHub) all(t *testing.T) []logline.Line {
	t.Helper()
	got, err := h.st.Last(context.Background(), "", "web", time.Time{}, 1000000)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func textsOf(ls []logline.Line) []string {
	var out []string
	for _, l := range ls {
		out = append(out, l.Text)
	}
	return out
}

func TestHubGap(t *testing.T) {
	h := newPlainHub(t)
	src := newHist("c1")
	log := src.log("c1")
	for i := 0; i < 10; i++ {
		log.write(hline(i))
	}
	r := startRun(t, src, "-hub", h.addr, "-host", "vps-1")
	waitLong(t, "the first lines to be stored", func() bool { return len(h.all(t)) == 10 })

	h.stop()
	for i := 10; i < 30; i++ {
		log.write(hline(i))
	}
	waitLong(t, "the agent to notice the loss", func() bool { return strings.Contains(r.errb.String(), "lost connection") })
	if code, done := r.returned(); done {
		t.Fatalf("the agent returned %d while the hub was away", code)
	}
	h.start(t)
	for i := 30; i < 40; i++ {
		log.write(hline(i))
	}
	waitLong(t, "every line to be stored", func() bool { return len(h.all(t)) >= 40 })
	if code, done := r.returned(); done {
		t.Fatalf("the agent returned %d", code)
	}
	if got := textsOf(h.all(t)); !reflect.DeepEqual(got, texts(0, 40)) {
		t.Errorf("stored %q, want msg 0..39 once each, in order", got)
	}
	if code := r.stop(t); code != 0 {
		t.Errorf("code = %d", code)
	}
	if s := r.errb.String(); strings.Count(s, "lost connection") != 1 || strings.Count(s, "is back") != 1 {
		t.Errorf("stderr = %q, want one lost and one back", s)
	}
}

// enrolledAgent enrols host at the hub and returns the path of its key file.
func enrolledAgent(t *testing.T, h *tlsHub, host string) string {
	t.Helper()
	_, secret, err := enroll.NewToken(h.fp)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := h.st.AddToken(context.Background(), enroll.Hash(secret), now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	key, err := hub.Enroll(context.Background(), h.addr, h.fp, secret, host)
	if err != nil {
		t.Fatal(err)
	}
	kf := filepath.Join(t.TempDir(), "agent.key")
	if err := enroll.SaveCredential(kf, enroll.Credential{Key: key, Fingerprint: h.fp, Host: host}); err != nil {
		t.Fatal(err)
	}
	return kf
}

func (h *tlsHub) all(t *testing.T) []logline.Line {
	t.Helper()
	got, err := h.st.Last(context.Background(), "", "web", time.Time{}, 1000000)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestHubGapTLS(t *testing.T) {
	h := startTLSStoreHub(t, t.TempDir())
	kf := enrolledAgent(t, h, "vps-1")
	src := newHist("c1")
	log := src.log("c1")
	for i := 0; i < 10; i++ {
		log.write(hline(i))
	}
	r := startRun(t, src, "-hub", h.addr, "-key-file", kf)
	waitLong(t, "the first lines to be stored", func() bool { return len(h.all(t)) == 10 })
	h.stop()
	for i := 10; i < 30; i++ {
		log.write(hline(i))
	}
	waitLong(t, "the agent to notice the loss", func() bool { return strings.Contains(r.errb.String(), "lost connection") })
	h.start(t)
	for i := 30; i < 40; i++ {
		log.write(hline(i))
	}
	waitLong(t, "every line to be stored", func() bool { return len(h.all(t)) >= 40 })
	if code, done := r.returned(); done {
		t.Fatalf("the agent returned %d", code)
	}
	got := h.all(t)
	if !reflect.DeepEqual(textsOf(got), texts(0, 40)) {
		t.Errorf("stored %q, want msg 0..39 once each, in order", textsOf(got))
	}
	for _, l := range got {
		if l.Host != "vps-1" {
			t.Errorf("line %q has host %q, want the enrolled vps-1", l.Text, l.Host)
		}
	}
	if code := r.stop(t); code != 0 {
		t.Errorf("code = %d", code)
	}
}

func TestHubRevokedWhileAway(t *testing.T) {
	h := startTLSStoreHub(t, t.TempDir())
	kf := enrolledAgent(t, h, "vps-1")
	cred, _ := enroll.LoadCredential(kf)
	src := newHist("c1")
	log := src.log("c1")
	log.write(hline(0))
	r := startRun(t, src, "-hub", h.addr, "-key-file", kf)
	waitLong(t, "the first line to be stored", func() bool { return len(h.all(t)) == 1 })
	h.stop()
	log.write(hline(1))
	waitLong(t, "the agent to notice the loss", func() bool { return strings.Contains(r.errb.String(), "lost connection") })
	// Revoke while the hub is away, then bring it back.
	st, err := store.Open(h.db)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RevokeAgent(context.Background(), "vps-1", time.Now()); err != nil {
		t.Fatal(err)
	}
	st.Close()
	before := h.lines()
	h.start(t)
	if code := r.wait(t, 30*time.Second); code != 1 {
		t.Fatalf("code = %d, stderr = %q", code, r.errb.String())
	}
	if n := strings.Count(r.errb.String(), "agent revoked"); n != 1 {
		t.Errorf("stderr = %q, want one message saying why", r.errb.String())
	}
	if n := strings.Count(h.errs.String(), "hub: refused agent at "); n != 1 {
		t.Errorf("the hub wrote %d refusal lines: %q", n, h.errs.String())
	}
	if h.lines()-before != 1 {
		t.Errorf("the hub wrote %d lines after the restart: %q", h.lines()-before, h.errs.String())
	}
	noSecrets(t, h, []string{cred.Key}, r.out.String(), r.errb.String())
}

func TestHubGapPastLimit(t *testing.T) {
	h := newPlainHub(t)
	const lines, lineSize = 220, 100 << 10 // 21.5 MiB, over the agent's 16 MiB
	pr, pw := io.Pipe()
	src := &fakeSource{r: pr, ids: []string{"c1"}, daemonName: "dd"}
	r := startRun(t, src, "-hub", h.addr)
	h.stop()
	var written atomic.Int32
	go func() {
		for i := 0; i < lines; i++ {
			text := fmt.Sprintf("%05d ", i) + strings.Repeat("x", lineSize)
			if _, err := pw.Write(frame(1, stamp(i)+" "+text+"\n")); err != nil {
				return
			}
			written.Add(1)
		}
	}()
	// The writer stalls when the agent stops reading.
	last, still := int32(-1), 0
	for still < 10 {
		time.Sleep(100 * time.Millisecond)
		n := written.Load()
		if n == last {
			still++
		} else {
			last, still = n, 0
		}
		if n == lines {
			t.Fatalf("the writer finished: the agent never stopped reading")
		}
	}
	if kept := int(last) * (lineSize + 512); kept > 16<<20+2*(lineSize+512) {
		t.Errorf("the agent took %d bytes in, over its 16 MiB", kept)
	}
	h.start(t)
	waitLong(t, "every line to be stored", func() bool { return len(h.all(t)) >= lines })
	got := h.all(t)
	if len(got) != lines {
		t.Fatalf("stored %d lines, want %d", len(got), lines)
	}
	for i, l := range got {
		if !strings.HasPrefix(l.Text, fmt.Sprintf("%05d ", i)) {
			t.Fatalf("line %d is %.10q", i, l.Text)
		}
	}
	pr.Close()
	r.stop(t)
}

func TestHubGapRecreated(t *testing.T) {
	h := newPlainHub(t)
	src := newHist("old")
	old := src.log("old")
	old.write(frame(1, stamp(1)+" dup\n"))
	old.write(hline(2))
	r := startRun(t, src, "-hub", h.addr, "-host", "vps-1")
	waitLong(t, "the old lines to be stored", func() bool { return len(h.all(t)) == 2 })
	h.stop()
	// The container is re-created under the same name: its first line has the
	// time and text of one the old container had.
	old.write(hline(3))
	old.end()
	fresh := src.start("fresh")
	fresh.write(frame(1, stamp(1)+" dup\n"))
	fresh.write(hline(4))
	h.start(t)
	waitLong(t, "all lines of both containers to be stored", func() bool { return len(h.all(t)) >= 5 })
	got := h.all(t)
	if len(got) != 5 {
		t.Fatalf("stored %d lines, want 5: %q", len(got), textsOf(got))
	}
	perID := map[string]int{}
	dups := 0
	for _, l := range got {
		perID[l.ContainerID]++
		if l.Text == "dup" {
			dups++
		}
	}
	if perID["id-old"] != 3 || perID["id-fresh"] != 2 || dups != 2 {
		t.Errorf("lines per container ID = %v, dup lines = %d", perID, dups)
	}
	r.stop(t)
}

func TestHubLate(t *testing.T) {
	addr := closedAddr(t)
	src := newHist("c1")
	log := src.log("c1")
	for i := 0; i < 5; i++ {
		log.write(hline(i))
	}
	r := startRun(t, src, "-hub", addr, "-host", "vps-1")
	waitLong(t, "the agent to say the hub is away", func() bool { return strings.Contains(r.errb.String(), "lost connection") })
	time.Sleep(300 * time.Millisecond)
	if code, done := r.returned(); done {
		t.Fatalf("the agent returned %d with the hub down", code)
	}
	h := &plainHub{db: filepath.Join(t.TempDir(), "t.db"), addr: addr}
	h.start(t)
	t.Cleanup(h.stop)
	waitLong(t, "the lines to arrive", func() bool { return len(h.all(t)) == 5 })
	if got := textsOf(h.all(t)); !reflect.DeepEqual(got, texts(0, 5)) {
		t.Errorf("stored %q", got)
	}
	if code := r.stop(t); code != 0 {
		t.Errorf("code = %d", code)
	}
}

func TestAgentRestart(t *testing.T) {
	// A history with twin lines: two with the same time and text.
	build := func() *histSource {
		src := newHist("c1")
		l := src.log("c1")
		l.write(hline(1))
		l.write(frame(1, stamp(2)+" twin\n"))
		l.write(frame(1, stamp(2)+" twin\n"))
		l.write(frame(2, stamp(2)+" twin\n")) // same text on stderr: another line
		l.write(hline(3))
		l.end()
		return src
	}
	const want = 5
	t.Run("restarts", func(t *testing.T) {
		h := newPlainHub(t)
		for i := 0; i < 4; i++ {
			var out, errb safeBuf
			if code := run(context.Background(), []string{"-hub", h.addr, "-host", "vps-1", "c1"}, build(), &out, &errb); code != 0 {
				t.Fatalf("run %d: code = %d, stderr = %q", i, code, errb.String())
			}
			if n := len(h.all(t)); n != want {
				t.Fatalf("after run %d the store holds %d lines, want %d: %q", i, n, want, textsOf(h.all(t)))
			}
		}
	})
	t.Run("lines stored before this change", func(t *testing.T) {
		h := newPlainHub(t)
		// Lines as an older agent stored them: no occurrence.
		var seed []logline.Line
		var out, errb safeBuf
		for _, l := range []struct {
			ts, text string
			st       logstream.Stream
		}{
			{stamp(1), "msg 1", logstream.Stdout}, {stamp(2), "twin", logstream.Stdout}, {stamp(2), "twin", logstream.Stdout},
			{stamp(2), "twin", logstream.Stderr}, {stamp(3), "msg 3", logstream.Stdout},
		} {
			tm, _ := time.Parse(time.RFC3339Nano, l.ts)
			seed = append(seed, logline.Line{Time: tm, Host: "vps-1", Container: "web", ContainerID: "id-c1", Image: "img:1", Stream: l.st, Text: l.text})
		}
		if err := h.st.Append(seed...); err != nil {
			t.Fatal(err)
		}
		if code := run(context.Background(), []string{"-hub", h.addr, "-host", "vps-1", "c1"}, build(), &out, &errb); code != 0 {
			t.Fatalf("code = %d, stderr = %q", code, errb.String())
		}
		if n := len(h.all(t)); n != want {
			t.Errorf("the store holds %d lines, want %d: %q", n, want, textsOf(h.all(t)))
		}
	})
}

// ---- Resuming after an agent restart (ADR 0046) ----

// secStamp is the time of line i of a log whose lines are a second apart.
func secStamp(i int) time.Time { return time.Date(2026, 12, 18, 14, 0, i, 0, time.UTC) }

// sline is line i of such a log: "msg i", i seconds past 14:00:00.
func sline(i int) []byte {
	return frame(1, fmt.Sprintf("%s msg %d\n", secStamp(i).Format("2006-01-02T15:04:05.000000000Z"), i))
}

// newSecHist is a Docker with container c1 holding lines from to to-1, one
// second apart, that honours since.
func newSecHist(id string, from, to int) *histSource {
	src := newHist(id)
	src.honourSince = true
	for i := from; i < to; i++ {
		src.log(id).write(sline(i))
	}
	return src
}

// countsPerID returns how many stored lines each container ID has.
func countsPerID(ls []logline.Line) map[string]int {
	m := map[string]int{}
	for _, l := range ls {
		m[l.ContainerID]++
	}
	return m
}

// restartTwice runs the agent against src until the store holds n lines, stops
// it, adds more lines, and runs it again until it holds n+more. It returns the
// since times of the container's Logs calls.
func restartTwice(t *testing.T, src *histSource, count func() int, args ...string) []time.Time {
	t.Helper()
	r := startRun(t, src, args...)
	waitLong(t, "the first lines to be stored", func() bool { return count() == 10 })
	if code := r.stop(t); code != 0 {
		t.Fatalf("first run: code = %d, stderr = %q", code, r.errb.String())
	}
	for i := 10; i < 15; i++ {
		src.log("c1").write(sline(i))
	}
	r2 := startRun(t, src, args...)
	waitLong(t, "the new lines to be stored", func() bool { return count() >= 15 })
	if code := r2.stop(t); code != 0 {
		t.Fatalf("second run: code = %d, stderr = %q", code, r2.errb.String())
	}
	return src.sincesOf("c1")
}

func TestAgentRestartResumes(t *testing.T) {
	h := newPlainHub(t)
	src := newSecHist("c1", 0, 10)
	sinces := restartTwice(t, src, func() int { return len(h.all(t)) }, "-hub", h.addr, "-host", "vps-1")
	if len(sinces) != 2 || !sinces[0].IsZero() || !sinces[1].Equal(secStamp(9).Add(-time.Second)) {
		t.Errorf("since times = %v, want zero then %v", sinces, secStamp(9).Add(-time.Second))
	}
	if got := textsOf(h.all(t)); !reflect.DeepEqual(got, texts(0, 15)) {
		t.Errorf("stored %q, want msg 0..14 once each, in order", got)
	}
}

func TestAgentRestartResumesTLS(t *testing.T) {
	h := startTLSStoreHub(t, t.TempDir())
	kf := enrolledAgent(t, h, "vps-1")
	src := newSecHist("c1", 0, 10)
	sinces := restartTwice(t, src, func() int { return len(h.all(t)) }, "-hub", h.addr, "-key-file", kf)
	if len(sinces) != 2 || !sinces[0].IsZero() || !sinces[1].Equal(secStamp(9).Add(-time.Second)) {
		t.Errorf("since times = %v, want zero then %v", sinces, secStamp(9).Add(-time.Second))
	}
	got := h.all(t)
	if !reflect.DeepEqual(textsOf(got), texts(0, 15)) {
		t.Errorf("stored %q, want msg 0..14 once each, in order", textsOf(got))
	}
	for _, l := range got {
		if l.Host != "vps-1" {
			t.Errorf("line %q has host %q, want the enrolled vps-1", l.Text, l.Host)
		}
	}
}

func TestAgentRestartRecreated(t *testing.T) {
	h := newPlainHub(t)
	old := newSecHist("old", 0, 5)
	r := startRun(t, old, "-hub", h.addr, "-host", "vps-1")
	waitLong(t, "the old lines to be stored", func() bool { return len(h.all(t)) == 5 })
	if code := r.stop(t); code != 0 {
		t.Fatalf("first run: code = %d", code)
	}
	// While the agent was down the container was re-created under the same
	// name. Its first line has the time and text of the old container's last.
	fresh := newSecHist("fresh", 4, 7)
	r2 := startRun(t, fresh, "-hub", h.addr, "-host", "vps-1")
	waitLong(t, "all lines of both containers to be stored", func() bool { return len(h.all(t)) >= 8 })
	if code := r2.stop(t); code != 0 {
		t.Fatalf("second run: code = %d, stderr = %q", code, r2.errb.String())
	}
	if s := fresh.sincesOf("fresh"); len(s) != 1 || !s[0].IsZero() {
		t.Errorf("since times of the new container = %v, want one zero", s)
	}
	got := h.all(t)
	if per := countsPerID(got); len(got) != 8 || per["id-old"] != 5 || per["id-fresh"] != 3 {
		t.Errorf("stored %d lines, per container ID %v; want 5 and 3", len(got), per)
	}
}

func TestStoppedWhileAgentDown(t *testing.T) {
	h := newPlainHub(t)
	src := newHist("c1")
	log := src.log("c1")
	for i := 0; i < 5; i++ {
		log.write(hline(i))
	}
	r := startRun(t, src, "-hub", h.addr, "-host", "vps-1")
	waitLong(t, "the first lines to be stored", func() bool { return len(h.all(t)) == 5 })
	if c := r.stop(t); c != 0 {
		t.Fatalf("run 1 exit code = %d", c)
	}

	// The container writes more and stops while the agent is down.
	for i := 5; i < 10; i++ {
		log.write(hline(i))
	}
	log.end()
	src.ids = nil
	src.stopped = []string{"c1"}

	r = startRun(t, src, "-hub", h.addr, "-host", "vps-1")
	waitLong(t, "every line to be stored", func() bool { return len(h.all(t)) >= 10 })
	time.Sleep(300 * time.Millisecond)
	if got := textsOf(h.all(t)); !slices.Equal(got, texts(0, 10)) {
		t.Fatalf("after run 2 the store has %q", got)
	}
	if _, done := r.returned(); done {
		t.Fatal("run 2 returned by itself")
	}
	r.stop(t)

	r = startRun(t, src, "-hub", h.addr, "-host", "vps-1")
	waitLong(t, "run 3 to read the container", func() bool { return len(src.sincesOf("c1")) >= 3 })
	time.Sleep(300 * time.Millisecond)
	if got := textsOf(h.all(t)); !slices.Equal(got, texts(0, 10)) {
		t.Errorf("after run 3 the store has %q", got)
	}
	r.stop(t)
}

// ---- Resuming in single-container mode (ADR 0053) ----

// noResumeLine is what an agent writes once when the hub it was given cannot
// say where to resume, as the test hubs without a store cannot.
func noResumeLine(addr string) string {
	return "agent: hub at " + addr + " cannot say where to resume (Unimplemented); reading containers from the start\n"
}

func TestSingleRestartResumes(t *testing.T) {
	h := newPlainHub(t)
	src := newSecHist("c1", 0, 10)
	sinces := restartTwice(t, src, func() int { return len(h.all(t)) }, "-hub", h.addr, "-host", "vps-1", "c1")
	if len(sinces) != 2 || !sinces[0].IsZero() || !sinces[1].Equal(secStamp(9).Add(-time.Second)) {
		t.Errorf("since times = %v, want zero then %v", sinces, secStamp(9).Add(-time.Second))
	}
	if got := textsOf(h.all(t)); !reflect.DeepEqual(got, texts(0, 15)) {
		t.Errorf("stored %q, want msg 0..14 once each, in order", got)
	}
}

func TestSingleRestartResumesTLS(t *testing.T) {
	h := startTLSStoreHub(t, t.TempDir())
	kf := enrolledAgent(t, h, "vps-1")
	src := newSecHist("c1", 0, 10)
	sinces := restartTwice(t, src, func() int { return len(h.all(t)) }, "-hub", h.addr, "-key-file", kf, "c1")
	if len(sinces) != 2 || !sinces[0].IsZero() || !sinces[1].Equal(secStamp(9).Add(-time.Second)) {
		t.Errorf("since times = %v, want zero then %v", sinces, secStamp(9).Add(-time.Second))
	}
	got := h.all(t)
	if !reflect.DeepEqual(textsOf(got), texts(0, 15)) {
		t.Errorf("stored %q, want msg 0..14 once each, in order", textsOf(got))
	}
	for _, l := range got {
		if l.Host != "vps-1" {
			t.Errorf("line %q has host %q, want the enrolled vps-1", l.Text, l.Host)
		}
	}
}

func TestSingleRestartRecreated(t *testing.T) {
	h := newPlainHub(t)
	old := newSecHist("old", 0, 5)
	r := startRun(t, old, "-hub", h.addr, "-host", "vps-1", "old")
	waitLong(t, "the old lines to be stored", func() bool { return len(h.all(t)) == 5 })
	if code := r.stop(t); code != 0 {
		t.Fatalf("first run: code = %d", code)
	}
	// The container was re-created under the same name. Its first line has the
	// time and text of the old container's last.
	fresh := newSecHist("fresh", 4, 7)
	r2 := startRun(t, fresh, "-hub", h.addr, "-host", "vps-1", "fresh")
	waitLong(t, "all lines of both containers to be stored", func() bool { return len(h.all(t)) >= 8 })
	if code := r2.stop(t); code != 0 {
		t.Fatalf("second run: code = %d, stderr = %q", code, r2.errb.String())
	}
	if s := fresh.sincesOf("fresh"); len(s) != 1 || !s[0].IsZero() {
		t.Errorf("since times of the new container = %v, want one zero", s)
	}
	got := h.all(t)
	if per := countsPerID(got); len(got) != 8 || per["id-old"] != 5 || per["id-fresh"] != 3 {
		t.Errorf("stored %d lines, per container ID %v; want 5 and 3", len(got), per)
	}
}

func TestSingleWithoutHubFromStart(t *testing.T) {
	src := newSecHist("c1", 0, 3)
	src.log("c1").end()
	var out, errb safeBuf
	if code := run(context.Background(), []string{"c1"}, src, &out, &errb); code != 0 {
		t.Fatalf("code = %d, stderr = %q", code, errb.String())
	}
	if s := src.sincesOf("c1"); len(s) != 1 || !s[0].IsZero() {
		t.Errorf("since times = %v, want one zero", s)
	}
	if errb.String() != "" {
		t.Errorf("stderr = %q", errb.String())
	}
}
