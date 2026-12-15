package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/hub"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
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
