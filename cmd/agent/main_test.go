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
	t.Run("hub unreachable", func(t *testing.T) {
		addr := closedAddr(t)
		src := &fakeSource{r: io.NopCloser(strings.NewReader(""))}
		var out, errb bytes.Buffer
		start := time.Now()
		code := run(context.Background(), []string{"-hub", addr, "c1"}, src, &out, &errb)
		if code != 1 {
			t.Errorf("code = %d", code)
		}
		if d := time.Since(start); d > 6*time.Second {
			t.Errorf("took %v", d)
		}
		if s := errb.String(); strings.Count(s, "\n") != 1 || !strings.Contains(s, addr) {
			t.Errorf("stderr = %q", s)
		}
		if src.logsCalls.Load() != 0 || src.nameCalls.Load() != 0 {
			t.Errorf("source used: Logs %d, Name %d", src.logsCalls.Load(), src.nameCalls.Load())
		}
	})
	t.Run("hub lost", func(t *testing.T) {
		addr, stop, _ := startHub(t)
		pr, pw := io.Pipe()
		defer pw.Close()
		src := &fakeSource{r: pr}
		var out, errb safeBuf
		codes := make(chan int, 1)
		go func() { codes <- run(context.Background(), []string{"-hub", addr, "c1"}, src, &out, &errb) }()
		waitFor(t, func() bool { return src.logsCalls.Load() > 0 })
		stop()
		var code int
		deadline := time.After(10 * time.Second)
	loop:
		for i := 0; ; i++ {
			go pw.Write(frame(1, fmt.Sprintf("2026-12-06T14:50:39.%09dZ hi\n", i)))
			select {
			case code = <-codes:
				break loop
			case <-deadline:
				t.Fatal("run did not return")
			case <-time.After(10 * time.Millisecond):
			}
		}
		if code != 1 {
			t.Errorf("code = %d", code)
		}
		if s := errb.String(); strings.Count(s, "\n") != 1 || !strings.Contains(s, addr) || strings.Contains(s, "agent: container") {
			t.Errorf("stderr = %q", s)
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
		if errb.String() != "" {
			t.Errorf("stderr = %q", errb.String())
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

func (h *tlsHub) start(t *testing.T) {
	t.Helper()
	cert, fp, err := enroll.LoadOrCreateCert(h.pem)
	if err != nil {
		t.Fatal(err)
	}
	if h.st, err = store.Open(h.db); err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h.fp, h.addr = fp, lis.Addr().String()
	var ctx context.Context
	ctx, h.cancel = context.WithCancel(context.Background())
	h.done = make(chan error, 1)
	go func() { h.done <- hub.ServeTLS(ctx, lis, cert, h.st, h.col, h.errs) }()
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
	if code != 0 || errs != "" {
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
	if code != 0 || errs != "" {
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
	if code != 0 || errs != "" {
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
	all = append(all, h.errs.String())

	for _, text := range all {
		for _, s := range secrets {
			if strings.Contains(text, s) {
				t.Errorf("output holds a secret: %q", text)
			}
		}
	}
}
