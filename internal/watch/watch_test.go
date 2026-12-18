package watch

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
)

// Every stamp is in 2001 so the clock can't fake it.
const (
	t1 = "2001-02-03T04:05:01.000000000Z"
	t2 = "2001-02-03T04:05:02.000000000Z"
	t3 = "2001-02-03T04:05:03.000000000Z"
)

func frame(stream byte, payload string) []byte {
	h := make([]byte, 8)
	h[0] = stream
	binary.BigEndian.PutUint32(h[4:], uint32(len(payload)))
	return append(h, payload...)
}

func stamped(ts, text string) []byte { return frame(1, ts+" "+text+"\n") }

func line(ts, name, text string) string { return ts + " " + name + " [stdout] " + text + "\n" }

// trackedReader is a pipe reader that records that it was closed.
type trackedReader struct {
	*io.PipeReader
	src    *fakeSource
	closed atomic.Bool
}

func (r *trackedReader) Close() error {
	if r.closed.CompareAndSwap(false, true) {
		r.src.open.Add(-1)
	}
	return r.PipeReader.Close()
}

type script struct {
	name    string
	info    logline.ContainerInfo
	nameErr error
	logsErr error
	readers []*trackedReader
	next    int
}

type fakeSource struct {
	mu        sync.Mutex
	scripts   map[string]*script
	running   []string
	runErr    error
	startsCtx context.Context
	order     []string
	sinces    map[string][]time.Time
	handed    []*trackedReader
	open      atomic.Int32
	maxOpen   atomic.Int32
	starts    chan string
	errs      chan error
}

func newFake() *fakeSource {
	return &fakeSource{
		scripts: map[string]*script{},
		sinces:  map[string][]time.Time{},
		starts:  make(chan string),
		errs:    make(chan error, 1),
	}
}

func (f *fakeSource) script(id string) *script {
	s, ok := f.scripts[id]
	if !ok {
		s = &script{name: "name-" + id}
		f.scripts[id] = s
	}
	return s
}

// pipe queues one more stream for id and returns its writer.
func (f *fakeSource) pipe(id string) *io.PipeWriter {
	f.mu.Lock()
	defer f.mu.Unlock()
	pr, pw := io.Pipe()
	s := f.script(id)
	s.readers = append(s.readers, &trackedReader{PipeReader: pr, src: f})
	return pw
}

func (f *fakeSource) calls(id string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.sinces[id])
}

func (f *fakeSource) Inspect(ctx context.Context, id string) (logline.ContainerInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.script(id)
	if s.nameErr != nil {
		return logline.ContainerInfo{}, s.nameErr
	}
	info := s.info
	info.Name = s.name
	return info, nil
}

func (f *fakeSource) Logs(ctx context.Context, id string, since time.Time) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sinces[id] = append(f.sinces[id], since)
	s := f.script(id)
	if s.logsErr != nil {
		return nil, s.logsErr
	}
	if s.next >= len(s.readers) {
		return nil, errors.New("no more streams scripted")
	}
	r := s.readers[s.next]
	s.next++
	f.handed = append(f.handed, r)
	n := f.open.Add(1)
	for {
		m := f.maxOpen.Load()
		if n <= m || f.maxOpen.CompareAndSwap(m, n) {
			break
		}
	}
	return r, nil
}

func (f *fakeSource) Running(ctx context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "Running")
	return f.running, f.runErr
}

func (f *fakeSource) Starts(ctx context.Context) (<-chan string, <-chan error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "Starts")
	f.startsCtx = ctx
	return f.starts, f.errs
}

type safeBuf struct {
	mu     sync.Mutex
	b      bytes.Buffer
	writes []string
}

func (s *safeBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes = append(s.writes, string(p))
	return s.b.Write(p)
}

func (s *safeBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func waitFor(t *testing.T, out *safeBuf, want string) {
	t.Helper()
	waitUntil(t, func() bool { return strings.Contains(out.String(), want) }, fmt.Sprintf("output to contain %q", want))
}

func waitUntil(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

type runner struct {
	cancel context.CancelFunc
	done   chan error
	out    *safeBuf
	errOut *safeBuf
}

func start(t *testing.T, f *fakeSource) *runner {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &runner{cancel: cancel, done: make(chan error, 1), out: &safeBuf{}, errOut: &safeBuf{}}
	go func() { r.done <- Run(ctx, f, logline.NewPrinter(r.out), r.out, r.errOut) }()
	t.Cleanup(cancel)
	return r
}

func (r *runner) stop(t *testing.T) error {
	t.Helper()
	r.cancel()
	select {
	case err := <-r.done:
		return err
	case <-time.After(time.Second):
		t.Fatal("Run did not return within 1s")
		return nil
	}
}

func (r *runner) notReturned(t *testing.T) {
	t.Helper()
	select {
	case err := <-r.done:
		t.Fatalf("Run returned early: %v", err)
	default:
	}
}

func TestRunFollowsRunning(t *testing.T) {
	f := newFake()
	f.running = []string{"a", "b"}
	pa, pb := f.pipe("a"), f.pipe("b")
	r := start(t, f)
	pa.Write(stamped(t1, "from-a"))
	pb.Write(stamped(t1, "from-b"))
	waitFor(t, r.out, line(t1, "name-a", "from-a"))
	waitFor(t, r.out, line(t1, "name-b", "from-b"))
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if f.calls(id) != 1 || !f.sinces[id][0].IsZero() {
			t.Errorf("Logs(%s) calls = %v", id, f.sinces[id])
		}
	}
	if len(f.order) != 2 || f.order[0] != "Starts" || f.order[1] != "Running" {
		t.Errorf("call order = %v, want Starts then Running", f.order)
	}
}

func TestRunLateStart(t *testing.T) {
	f := newFake()
	pc := f.pipe("c")
	r := start(t, f)
	f.starts <- "c"
	pc.Write(stamped(t1, "late"))
	waitFor(t, r.out, line(t1, "name-c", "late"))
	r.stop(t)
}

func TestRunRestart(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	p1, p2 := f.pipe("a"), f.pipe("a")
	r := start(t, f)
	p1.Write(stamped(t1, "one"))
	p1.Write(stamped(t2, "two"))
	p1.Close()
	waitFor(t, r.out, "container \"name-a\" stopped\n")
	f.starts <- "a"
	waitUntil(t, func() bool { return f.calls("a") == 2 }, "second Logs call")
	go func() {
		p2.Write(stamped(t1, "one"))
		p2.Write(stamped(t2, "two"))
		p2.Write(stamped(t3, "three"))
		p2.Close()
	}()
	waitFor(t, r.out, line(t3, "name-a", "three"))
	waitUntil(t, func() bool { return strings.Count(r.out.String(), "stopped") == 2 }, "second stopped")
	out := r.out.String()
	for _, l := range []string{line(t1, "name-a", "one"), line(t2, "name-a", "two"), line(t3, "name-a", "three")} {
		if n := strings.Count(out, l); n != 1 {
			t.Errorf("%q printed %d times in %q", l, n, out)
		}
	}
	if i, j := strings.Index(out, "one"), strings.Index(out, "three"); i > j {
		t.Errorf("out of order: %q", out)
	}
	if got := f.sinces["a"][1]; got.Format(time.RFC3339Nano) != t2 && !got.Equal(mustParse(t, t2)) {
		t.Errorf("second since = %v, want %s", got, t2)
	}
	r.stop(t)
}

func mustParse(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestRunRestartEventBeforeEnd(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	p1, p2 := f.pipe("a"), f.pipe("a")
	r := start(t, f)
	p1.Write(stamped(t1, "one"))
	waitFor(t, r.out, "one\n")
	f.starts <- "a"
	time.Sleep(50 * time.Millisecond)
	if n := f.calls("a"); n != 1 {
		t.Fatalf("Logs calls before the old stream ended = %d", n)
	}
	p1.Close()
	waitUntil(t, func() bool { return f.calls("a") == 2 }, "reopen")
	go func() {
		p2.Write(stamped(t1, "one"))
		p2.Write(stamped(t2, "two"))
		p2.Close()
	}()
	waitUntil(t, func() bool { return strings.Count(r.out.String(), "stopped") == 2 }, "second stopped")
	time.Sleep(50 * time.Millisecond)
	if n := f.calls("a"); n != 2 {
		t.Errorf("Logs calls = %d, want exactly 2", n)
	}
	out := r.out.String()
	if n := strings.Count(out, "one\n"); n != 1 {
		t.Errorf("line one printed %d times in %q", n, out)
	}
	if n := strings.Count(out, "two\n"); n != 1 {
		t.Errorf("line two printed %d times in %q", n, out)
	}
	r.stop(t)
}

func TestRunRestartEqualTimestamps(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	p1, p2 := f.pipe("a"), f.pipe("a")
	r := start(t, f)
	p1.Write(stamped(t2, "x1"))
	p1.Write(stamped(t2, "x2"))
	p1.Close()
	waitFor(t, r.out, "stopped")
	f.starts <- "a"
	waitUntil(t, func() bool { return f.calls("a") == 2 }, "reopen")
	go func() {
		p2.Write(stamped(t2, "x1"))
		p2.Write(stamped(t2, "x2"))
		p2.Write(stamped(t2, "x3"))
		p2.Close()
	}()
	waitUntil(t, func() bool { return strings.Count(r.out.String(), "stopped") == 2 }, "second stopped")
	out := r.out.String()
	for _, w := range []string{"x1\n", "x2\n", "x3\n"} {
		if n := strings.Count(out, w); n != 1 {
			t.Errorf("%q printed %d times in %q", w, n, out)
		}
	}
	r.stop(t)
}

func TestRunOneStops(t *testing.T) {
	f := newFake()
	f.running = []string{"a", "b"}
	pa, pb := f.pipe("a"), f.pipe("b")
	r := start(t, f)
	pa.Close()
	waitFor(t, r.out, "container \"name-a\" stopped\n")
	pb.Write(stamped(t1, "still here"))
	waitFor(t, r.out, line(t1, "name-b", "still here"))
	r.notReturned(t)
	r.stop(t)
}

func TestRunShutdown(t *testing.T) {
	f := newFake()
	f.running = []string{"a", "b", "c"}
	for _, id := range f.running {
		f.pipe(id)
	}
	before := runtime.NumGoroutine()
	r := start(t, f)
	waitUntil(t, func() bool { return f.calls("a")+f.calls("b")+f.calls("c") == 3 }, "three followers")
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.out.String(), "stopped") {
		t.Errorf("out = %q", r.out.String())
	}
	if len(f.handed) != 3 {
		t.Fatalf("handed %d readers", len(f.handed))
	}
	for _, h := range f.handed {
		if !h.closed.Load() {
			t.Error("a stream was left open")
		}
	}
	if f.startsCtx.Err() == nil {
		t.Error("the events context was not cancelled")
	}
	waitUntil(t, func() bool { return runtime.NumGoroutine() <= before }, "goroutines to return to start count")
}

func TestRunNoInterleave(t *testing.T) {
	const n, lines = 8, 200
	f := newFake()
	writers := make([]*io.PipeWriter, n)
	for i := range writers {
		id := fmt.Sprintf("c%d", i)
		f.running = append(f.running, id)
		writers[i] = f.pipe(id)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &safeBuf{}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, f, logline.NewPrinter(out), out, &safeBuf{}) }()
	var wg sync.WaitGroup
	for i, w := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < lines; j++ {
				w.Write(stamped(fmt.Sprintf("2001-02-03T04:05:06.%09dZ", j), fmt.Sprintf("m%d-%d", i, j)))
			}
			w.Close()
		}()
	}
	wg.Wait()
	waitUntil(t, func() bool { return strings.Count(out.String(), "stopped") == n }, "all stopped lines")
	cancel()
	<-done
	out.mu.Lock()
	defer out.mu.Unlock()
	logLines := 0
	for _, w := range out.writes {
		if !strings.HasSuffix(w, "\n") || strings.Count(w, "\n") != 1 {
			t.Fatalf("Write is not exactly one line: %q", w)
		}
		if !strings.Contains(w, "stopped") {
			logLines++
		}
	}
	if logLines != n*lines {
		t.Errorf("got %d lines, want %d", logLines, n*lines)
	}
}

func TestRunContainerError(t *testing.T) {
	f := newFake()
	f.running = []string{"x", "z", "v", "ok"}
	f.script("x").logsErr = errors.New("boom")
	f.script("v").nameErr = errors.New("No such container")
	pz := f.pipe("z")
	pok := f.pipe("ok")
	r := start(t, f)
	pz.Write(frame(1, "no timestamp here\n"))
	waitUntil(t, func() bool { return strings.Count(r.errOut.String(), "agent: ") == 3 }, "three error lines")
	pok.Write(stamped(t1, "fine"))
	waitFor(t, r.out, line(t1, "name-ok", "fine"))
	e := r.errOut.String()
	for _, id := range []string{"x", "z", "v"} {
		if n := strings.Count(e, fmt.Sprintf("agent: container %q: ", id)); n != 1 {
			t.Errorf("%s: %d error lines in %q", id, n, e)
		}
	}
	r.stop(t)
}

func TestRunListError(t *testing.T) {
	f := newFake()
	f.runErr = errors.New("daemon gone")
	err := Run(context.Background(), f, logline.NewPrinter(&safeBuf{}), &safeBuf{}, &safeBuf{})
	if err == nil || !strings.Contains(err.Error(), "listing containers") {
		t.Fatalf("err = %v", err)
	}
	if f.startsCtx.Err() == nil {
		t.Error("the events context was not cancelled")
	}
}

func TestRunEventsError(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	f.pipe("a")
	r := start(t, f)
	waitUntil(t, func() bool { return f.calls("a") == 1 }, "follower")
	f.errs <- io.EOF
	select {
	case err := <-r.done:
		if err == nil || !strings.Contains(err.Error(), "docker events") {
			t.Fatalf("err = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not return")
	}
	if !f.handed[0].closed.Load() {
		t.Error("stream left open")
	}
}

func TestRunDuplicateStart(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	f.pipe("a")
	r := start(t, f)
	waitUntil(t, func() bool { return f.calls("a") == 1 }, "follower")
	f.starts <- "a"
	time.Sleep(50 * time.Millisecond)
	if n := f.calls("a"); n != 1 {
		t.Errorf("Logs calls = %d, want 1", n)
	}
	if m := f.maxOpen.Load(); m != 1 {
		t.Errorf("max concurrent streams = %d", m)
	}
	r.stop(t)
}

type collectSink struct {
	mu    sync.Mutex
	lines []logline.Line
}

func (c *collectSink) Send(l logline.Line) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lines = append(c.lines, l)
	return nil
}

func (c *collectSink) get() []logline.Line {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]logline.Line(nil), c.lines...)
}

func TestRunCarriesContainerInfo(t *testing.T) {
	f := newFake()
	f.running = []string{"a", "b"}
	f.script("a").info = logline.ContainerInfo{ID: "id-a", Image: "img-a", ComposeProject: "pa", ComposeService: "sa"}
	f.script("b").info = logline.ContainerInfo{ID: "id-b", Image: "img-b"}
	wa, wb := f.pipe("a"), f.pipe("b")
	var col collectSink
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Run(ctx, f, &col, &safeBuf{}, &safeBuf{}) }()
	wa.Write(stamped(t1, "from-a"))
	wb.Write(stamped(t1, "from-b"))
	waitUntil(t, func() bool { return len(col.get()) == 2 }, "two lines")
	cancel()
	<-done
	for _, l := range col.get() {
		switch l.Container {
		case "name-a":
			if l.ContainerID != "id-a" || l.Image != "img-a" || l.ComposeProject != "pa" || l.ComposeService != "sa" {
				t.Errorf("a line = %+v", l)
			}
		case "name-b":
			if l.ContainerID != "id-b" || l.Image != "img-b" || l.ComposeProject != "" {
				t.Errorf("b line = %+v", l)
			}
		default:
			t.Errorf("unexpected container %q", l.Container)
		}
	}
}

// blockingSink blocks every Send until release is closed, like a hub
// client that is at its limit while the hub is away.
type blockingSink struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (b *blockingSink) Send(logline.Line) error {
	b.once.Do(func() { close(b.entered) })
	<-b.release
	return nil
}

func TestRunStartWhileSinkBlocked(t *testing.T) {
	f := newFake()
	f.running = []string{"a", "b"}
	pa, pb := f.pipe("a"), f.pipe("b")
	pc := f.pipe("c")
	sink := &blockingSink{entered: make(chan struct{}), release: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out, errOut := &safeBuf{}, &safeBuf{}
	done := make(chan error, 1)
	go func() { done <- Run(ctx, f, sink, out, errOut) }()
	t.Cleanup(func() {
		select {
		case <-sink.release:
		default:
			close(sink.release)
		}
	})

	go pa.Write(stamped(t1, "stuck"))
	select {
	case <-sink.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the sink was never reached")
	}
	// The sink is blocked now. A container stops, and the loop must still say so.
	pb.Close()
	waitFor(t, out, "container \"name-b\" stopped\n")
	// Another container starts, and its logs must still be opened.
	f.starts <- "c"
	waitUntil(t, func() bool { return f.calls("c") == 1 }, "the logs of c to be opened")
	_ = pc

	cancel()
	close(sink.release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not return within 1s after cancel")
	}
}
