package watch

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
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
	stopped   []string
	stopErr   error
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

func (f *fakeSource) Stopped(ctx context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.order = append(f.order, "Stopped")
	return f.stopped, f.stopErr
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
	if want := []string{"Starts", "Running", "Stopped"}; !slices.Equal(f.order, want) {
		t.Errorf("call order = %v, want %v", f.order, want)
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

// setRunning replaces the list of running containers.
func (f *fakeSource) setRunning(ids ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.running = ids
}

// setRunErr makes Running fail with err, or succeed again when err is nil.
func (f *fakeSource) setRunErr(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runErr = err
}

func (f *fakeSource) setNameErr(id string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.script(id).nameErr = err
}

func (f *fakeSource) sinceOf(id string, i int) time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sinces[id][i]
}

func (f *fakeSource) runningCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, o := range f.order {
		if o == "Running" {
			n++
		}
	}
	return n
}

func startWith(t *testing.T, f Source, wait func(int) time.Duration) *runner {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &runner{cancel: cancel, done: make(chan error, 1), out: &safeBuf{}, errOut: &safeBuf{}}
	go func() { r.done <- run(ctx, f, logline.NewPrinter(r.out), r.out, r.errOut, wait) }()
	t.Cleanup(cancel)
	return r
}

func fixedWait(d time.Duration) func(int) time.Duration {
	return func(int) time.Duration { return d }
}

func TestRunRetryAfterReadError(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	p1, p2 := f.pipe("a"), f.pipe("a")
	r := startWith(t, f, fixedWait(time.Millisecond))
	p1.Write(stamped(t1, "one"))
	p1.CloseWithError(errors.New("read failed"))
	waitUntil(t, func() bool { return f.calls("a") == 2 }, "second Logs call")
	if got := f.sinceOf("a", 1); !got.Equal(mustParse(t, t1)) {
		t.Errorf("second since = %v, want %s", got, t1)
	}
	if strings.Contains(r.out.String(), "stopped") {
		t.Errorf("stopped written after a failure: %q", r.out.String())
	}
	go func() {
		p2.Write(stamped(t1, "one"))
		p2.Write(stamped(t2, "two"))
		p2.Close()
	}()
	waitFor(t, r.out, "stopped")
	out := r.out.String()
	for _, w := range []string{"one\n", "two\n"} {
		if n := strings.Count(out, w); n != 1 {
			t.Errorf("%q printed %d times in %q", w, n, out)
		}
	}
	if n := strings.Count(r.errOut.String(), `agent: container "a": `); n != 1 {
		t.Errorf("%d error lines in %q", n, r.errOut.String())
	}
	r.stop(t)
}

func TestRunRetryAfterInspectError(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	f.script("a").nameErr = errors.New("No such container")
	p := f.pipe("a")
	r := startWith(t, f, func(int) time.Duration {
		f.setNameErr("a", nil)
		return time.Millisecond
	})
	go func() {
		p.Write(stamped(t1, "one"))
		p.Close()
	}()
	waitFor(t, r.out, "stopped")
	if n := strings.Count(r.out.String(), "one\n"); n != 1 {
		t.Errorf("one printed %d times", n)
	}
	if n := strings.Count(r.errOut.String(), `agent: container "a": `); n != 1 {
		t.Errorf("%d error lines in %q", n, r.errOut.String())
	}
	r.stop(t)
}

func TestRetryWait(t *testing.T) {
	cases := map[int]time.Duration{
		0: 250 * time.Millisecond, 1: 500 * time.Millisecond, 2: time.Second,
		5: 8 * time.Second, 6: 15 * time.Second, 1000: 15 * time.Second,
	}
	for n, want := range cases {
		if got := retryWait(n); got != want {
			t.Errorf("retryWait(%d) = %v, want %v", n, got, want)
		}
	}
}

func TestRunRetryWaitResets(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	var ps []*io.PipeWriter
	for i := 0; i < 6; i++ {
		ps = append(ps, f.pipe("a"))
	}
	var mu sync.Mutex
	var args []int
	r := startWith(t, f, func(n int) time.Duration {
		mu.Lock()
		defer mu.Unlock()
		args = append(args, n)
		return time.Millisecond
	})
	fail := errors.New("read failed")
	go func() {
		for i, p := range ps {
			waitUntil(t, func() bool { return f.calls("a") == i+1 }, "Logs call")
			switch i {
			case 2:
				p.Write(stamped(t1, "one"))
				p.CloseWithError(fail)
			case 5:
				p.Close()
			default:
				p.CloseWithError(fail)
			}
		}
	}()
	waitFor(t, r.out, "stopped")
	mu.Lock()
	got := fmt.Sprint(args)
	mu.Unlock()
	// The try that sent a line resets the count: after tries 1, 2 the waits
	// are 0 and 1; try 3 sent a line, so 0; tries 4 and 5 give 1 and 2.
	if got != "[0 1 0 1 2]" {
		t.Errorf("wait arguments = %s, want [0 1 0 1 2]", got)
	}
	if n := strings.Count(r.errOut.String(), "agent: "); n != 2 {
		t.Errorf("%d error lines in %q, want 2", n, r.errOut.String())
	}
	r.stop(t)
}

func TestRunRetryContainerGone(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	p1, p2 := f.pipe("a"), f.pipe("a")
	r := startWith(t, f, func(int) time.Duration {
		f.setRunning()
		return time.Millisecond
	})
	p1.Write(stamped(t1, "one"))
	p1.CloseWithError(errors.New("read failed"))
	waitFor(t, r.errOut, "trying again")
	time.Sleep(100 * time.Millisecond)
	if n := f.calls("a"); n != 1 {
		t.Fatalf("Logs calls = %d, want 1", n)
	}
	r.notReturned(t)
	f.starts <- "a"
	waitUntil(t, func() bool { return f.calls("a") == 2 }, "second Logs call")
	if got := f.sinceOf("a", 1); !got.Equal(mustParse(t, t1)) {
		t.Errorf("second since = %v, want %s", got, t1)
	}
	_ = p2
	r.stop(t)
}

func TestRunRetryListError(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	p1, p2 := f.pipe("a"), f.pipe("a")
	var mu sync.Mutex
	n := 0
	r := startWith(t, f, func(int) time.Duration {
		mu.Lock()
		defer mu.Unlock()
		n++
		switch n {
		case 1:
			f.setRunErr(errors.New("daemon busy"))
		case 3:
			f.setRunErr(nil)
		}
		return time.Millisecond
	})
	p1.CloseWithError(errors.New("read failed"))
	waitUntil(t, func() bool { return f.calls("a") == 2 }, "second Logs call")
	if c := strings.Count(r.errOut.String(), "agent: "); c != 1 {
		t.Errorf("%d error lines in %q, want 1", c, r.errOut.String())
	}
	r.notReturned(t)
	_ = p2
	r.stop(t)
}

func TestRunRetryStartDuringWait(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	p1, p2 := f.pipe("a"), f.pipe("a")
	r := startWith(t, f, fixedWait(time.Hour))
	p1.Write(stamped(t1, "one"))
	p1.CloseWithError(errors.New("read failed"))
	waitFor(t, r.errOut, "trying again")
	f.starts <- "a"
	waitUntil(t, func() bool { return f.calls("a") == 2 }, "second Logs call")
	if got := f.sinceOf("a", 1); !got.Equal(mustParse(t, t1)) {
		t.Errorf("second since = %v, want %s", got, t1)
	}
	if m := f.maxOpen.Load(); m != 1 {
		t.Errorf("max concurrent streams = %d", m)
	}
	_ = p2
	r.stop(t)
}

func TestRunRetryStaleTimer(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	p1, p2 := f.pipe("a"), f.pipe("a")
	r := startWith(t, f, fixedWait(300*time.Millisecond))
	p1.Write(stamped(t1, "one"))
	p1.CloseWithError(errors.New("read failed"))
	waitFor(t, r.errOut, "trying again")
	sawError := time.Now()
	f.starts <- "a"
	p2.Close()
	waitFor(t, r.out, "stopped")
	if time.Since(sawError) >= 300*time.Millisecond {
		t.Fatal("order not forced")
	}
	time.Sleep(500 * time.Millisecond)
	if n := f.calls("a"); n != 2 {
		t.Errorf("Logs calls = %d, want 2", n)
	}
	if n := f.runningCalls(); n != 1 {
		t.Errorf("Running calls = %d, want 1", n)
	}
	r.stop(t)
}

func TestRunRetryShutdownDuringWait(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	p1 := f.pipe("a")
	before := runtime.NumGoroutine()
	r := startWith(t, f, fixedWait(time.Hour))
	p1.CloseWithError(errors.New("read failed"))
	waitFor(t, r.errOut, "trying again")
	if err := r.stop(t); err != nil {
		t.Fatal(err)
	}
	if n := f.calls("a"); n != 1 {
		t.Errorf("Logs calls = %d, want 1", n)
	}
	waitUntil(t, func() bool { return runtime.NumGoroutine() <= before }, "goroutines to return to start count")
}

func TestRunNoRetryAfterStop(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	p := f.pipe("a")
	r := startWith(t, f, fixedWait(time.Millisecond))
	p.Close()
	waitFor(t, r.out, "stopped")
	time.Sleep(100 * time.Millisecond)
	if n := f.calls("a"); n != 1 {
		t.Errorf("Logs calls = %d, want 1", n)
	}
	r.stop(t)
}

// gatedSource wraps the fake so that, once armed, the next Running call signals
// on enter and then waits on gate.
type gatedSource struct {
	*fakeSource
	gmu         sync.Mutex
	enter, gate chan struct{}
}

func (g *gatedSource) arm(enter, gate chan struct{}) {
	g.gmu.Lock()
	g.enter, g.gate = enter, gate
	g.gmu.Unlock()
}

func (g *gatedSource) Running(ctx context.Context) ([]string, error) {
	g.gmu.Lock()
	enter, gate := g.enter, g.gate
	g.enter, g.gate = nil, nil
	g.gmu.Unlock()
	if gate != nil {
		enter <- struct{}{}
		<-gate
	}
	return g.fakeSource.Running(ctx)
}

// A start event that arrives while the retry's Running call is in flight, and
// that finds the container not listed, must still open it.
func TestRunRetryStartDuringRunningCheck(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	p1, p2 := f.pipe("a"), f.pipe("a")
	enter, gate := make(chan struct{}), make(chan struct{})
	g := &gatedSource{fakeSource: f}
	r := startWith(t, g, func(int) time.Duration {
		f.mu.Lock()
		f.running = nil
		f.mu.Unlock()
		g.arm(enter, gate)
		return time.Millisecond
	})
	p1.Write(stamped(t1, "one"))
	p1.CloseWithError(errors.New("read failed"))
	select {
	case <-enter:
	case <-time.After(2 * time.Second):
		t.Fatal("retry never called Running")
	}
	f.starts <- "a"
	close(gate)
	waitUntil(t, func() bool { return f.calls("a") == 2 }, "second Logs call")
	if got := f.sinceOf("a", 1); !got.Equal(mustParse(t, t1)) {
		t.Errorf("second since = %v, want %s", got, t1)
	}
	_ = p2
	r.stop(t)
}

// ---- RunFrom (ADR 0046) ----

// t0 is more than a second before t1 and t2.
const t0 = "2001-02-03T04:05:00.000000000Z"

// fakeResumer answers from a list and records what it was asked. With gate
// set, each call waits for it, or for its context.
type fakeResumer struct {
	mu      sync.Mutex
	answers []time.Time // the nth call returns answers[n]; the last one repeats
	errs    []error     // the nth call returns errs[n] when it is not nil
	gate    chan struct{}
	entered chan struct{}
	asked   []logline.ContainerInfo
}

func (r *fakeResumer) ResumeFrom(ctx context.Context, info logline.ContainerInfo) (time.Time, error) {
	r.mu.Lock()
	n := len(r.asked)
	r.asked = append(r.asked, info)
	gate, entered := r.gate, r.entered
	var ans time.Time
	if len(r.answers) > 0 {
		ans = r.answers[min(n, len(r.answers)-1)]
	}
	var err error
	if n < len(r.errs) {
		err = r.errs[n]
	}
	r.mu.Unlock()
	if entered != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
	}
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return time.Time{}, ctx.Err()
		}
	}
	return ans, err
}

func (r *fakeResumer) calls() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.asked)
}

func startFrom(t *testing.T, f Source, res Resumer, wait func(int) time.Duration) *runner {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &runner{cancel: cancel, done: make(chan error, 1), out: &safeBuf{}, errOut: &safeBuf{}}
	go func() { r.done <- runFrom(ctx, f, logline.NewPrinter(r.out), res, r.out, r.errOut, wait) }()
	t.Cleanup(cancel)
	return r
}

func TestRunFromResumes(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	pa := f.pipe("a")
	res := &fakeResumer{answers: []time.Time{mustParse(t, t2)}}
	r := startFrom(t, f, res, fixedWait(time.Millisecond))
	go func() {
		pa.Write(stamped(t0, "old"))
		pa.Write(stamped(t1, "margin"))
		pa.Write(stamped(t2, "answer"))
		pa.Write(stamped(t3, "new"))
	}()
	waitFor(t, r.out, line(t3, "name-a", "new"))
	if got := f.sinceOf("a", 0); !got.Equal(mustParse(t, t2).Add(-time.Second)) {
		t.Errorf("since = %v, want the answer minus 1 s", got)
	}
	out := r.out.String()
	if strings.Contains(out, "old") {
		t.Errorf("a line more than a second before the answer was sent: %q", out)
	}
	for _, l := range []string{line(t1, "name-a", "margin"), line(t2, "name-a", "answer"), line(t3, "name-a", "new")} {
		if n := strings.Count(out, l); n != 1 {
			t.Errorf("%q printed %d times in %q", l, n, out)
		}
	}
	if len(res.asked) != 1 || res.asked[0].Name != "name-a" {
		t.Errorf("asked = %+v", res.asked)
	}
	r.stop(t)
}

func TestRunFromResumeZero(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	pa := f.pipe("a")
	res := &fakeResumer{}
	r := startFrom(t, f, res, fixedWait(time.Millisecond))
	go func() {
		pa.Write(stamped(t0, "old"))
		pa.Write(stamped(t1, "one"))
	}()
	waitFor(t, r.out, line(t1, "name-a", "one"))
	if got := f.sinceOf("a", 0); !got.IsZero() {
		t.Errorf("since = %v, want zero", got)
	}
	if !strings.Contains(r.out.String(), line(t0, "name-a", "old")) {
		t.Errorf("out = %q", r.out.String())
	}
	r.stop(t)
}

func TestRunFromResumeOnce(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	p1, p2 := f.pipe("a"), f.pipe("a")
	res := &fakeResumer{answers: []time.Time{mustParse(t, t2)}}
	r := startFrom(t, f, res, fixedWait(time.Millisecond))
	go func() {
		p1.Write(stamped(t2, "two"))
		p1.Write(stamped(t3, "three"))
		p1.Close()
	}()
	waitFor(t, r.out, "container \"name-a\" stopped\n")
	f.starts <- "a"
	waitUntil(t, func() bool { return f.calls("a") == 2 }, "second Logs call")
	if got := f.sinceOf("a", 1); !got.Equal(mustParse(t, t3)) {
		t.Errorf("second since = %v, want the saved position %s", got, t3)
	}
	_ = p2
	if n := res.calls(); n != 1 {
		t.Errorf("the resumer was asked %d times, want 1", n)
	}
	r.stop(t)
}

func TestRunFromStartDuringResume(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	p1, p2 := f.pipe("a"), f.pipe("a")
	res := &fakeResumer{answers: []time.Time{mustParse(t, t2)}, gate: make(chan struct{}), entered: make(chan struct{}, 1)}
	r := startFrom(t, f, res, fixedWait(time.Millisecond))
	select {
	case <-res.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the resumer was never asked")
	}
	f.starts <- "a" // arrives while the question is pending
	close(res.gate)
	go func() {
		p1.Write(stamped(t2, "two"))
		p1.Close()
	}()
	waitUntil(t, func() bool { return f.calls("a") == 2 }, "the container to be reopened")
	if got := f.sinceOf("a", 1); !got.Equal(mustParse(t, t2)) {
		t.Errorf("second since = %v, want the saved position %s", got, t2)
	}
	go func() {
		p2.Write(stamped(t3, "three"))
		p2.Close()
	}()
	waitUntil(t, func() bool { return strings.Count(r.out.String(), "stopped") == 2 }, "second stopped")
	if n := res.calls(); n != 1 {
		t.Errorf("the resumer was asked %d times, want 1", n)
	}
	r.stop(t)
}

func TestRunFromShutdownDuringResume(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	f.pipe("a")
	res := &fakeResumer{gate: make(chan struct{}), entered: make(chan struct{}, 1)}
	r := startFrom(t, f, res, fixedWait(time.Millisecond))
	select {
	case <-res.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("the resumer was never asked")
	}
	if err := r.stop(t); err != nil { // fails if it takes over 1 s
		t.Fatal(err)
	}
	if s := r.out.String() + r.errOut.String(); s != "" {
		t.Errorf("shutdown wrote %q", s)
	}
	if n := f.calls("a"); n != 0 {
		t.Errorf("Logs called %d times", n)
	}
}

func TestRunFromResumeError(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	pa := f.pipe("a")
	res := &fakeResumer{answers: []time.Time{{}, mustParse(t, t2)}, errs: []error{errors.New("hub on fire")}}
	r := startFrom(t, f, res, fixedWait(time.Millisecond))
	waitFor(t, r.errOut, "trying again")
	go func() {
		pa.Write(stamped(t0, "old"))
		pa.Write(stamped(t2, "two"))
	}()
	waitFor(t, r.out, line(t2, "name-a", "two"))
	if n := res.calls(); n != 2 {
		t.Errorf("the resumer was asked %d times, want 2", n)
	}
	if got := f.sinceOf("a", 0); !got.Equal(mustParse(t, t2).Add(-time.Second)) {
		t.Errorf("since = %v, want the second answer minus 1 s", got)
	}
	if n := f.calls("a"); n != 1 {
		t.Errorf("Logs called %d times, want 1", n)
	}
	msg := r.errOut.String()
	if strings.Count(msg, "trying again") != 1 || !strings.Contains(msg, "asking the hub where to resume: hub on fire") {
		t.Errorf("errOut = %q", msg)
	}
	if strings.Contains(r.out.String(), "old") {
		t.Errorf("out = %q", r.out.String())
	}
	r.stop(t)
}

func TestRunFromNilResumer(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	pa := f.pipe("a")
	r := startFrom(t, f, nil, fixedWait(time.Millisecond))
	go pa.Write(stamped(t1, "one"))
	waitFor(t, r.out, line(t1, "name-a", "one"))
	if got := f.sinceOf("a", 0); !got.IsZero() {
		t.Errorf("since = %v, want zero", got)
	}
	r.stop(t)
}

// ---- stopped containers (issue 47) ----

func TestRunReadsStopped(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	f.stopped = []string{"s"}
	f.pipe("a")
	ps := f.pipe("s")
	r := start(t, f)
	ps.Write(stamped(t1, "old"))
	ps.Close()
	waitFor(t, r.out, line(t1, "name-s", "old"))
	waitFor(t, r.out, "container \"name-s\" stopped\n")
	time.Sleep(100 * time.Millisecond)
	if f.calls("s") != 1 || !f.sinceOf("s", 0).IsZero() {
		t.Errorf("Logs(s) calls = %v", f.sinces["s"])
	}
	if f.calls("a") != 1 {
		t.Errorf("Logs(a) calls = %d", f.calls("a"))
	}
	f.mu.Lock()
	order := slices.Clone(f.order)
	f.mu.Unlock()
	if want := []string{"Starts", "Running", "Stopped"}; !slices.Equal(order, want) {
		t.Errorf("call order = %v, want %v", order, want)
	}
	r.stop(t)
}

func TestRunStoppedAlsoRunning(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	f.stopped = []string{"a"}
	f.pipe("a")
	r := start(t, f)
	time.Sleep(50 * time.Millisecond)
	if n := f.calls("a"); n != 1 {
		t.Errorf("Logs(a) calls = %d, want 1", n)
	}
	if m := f.maxOpen.Load(); m != 1 {
		t.Errorf("maxOpen = %d, want 1", m)
	}
	r.stop(t)
}

func TestRunStoppedStartsDuringRead(t *testing.T) {
	f := newFake()
	f.stopped = []string{"s"}
	p1, p2 := f.pipe("s"), f.pipe("s")
	r := start(t, f)
	p1.Write(stamped(t1, "one"))
	p1.Write(stamped(t2, "two"))
	waitUntil(t, func() bool { return f.calls("s") == 1 }, "first Logs call")
	waitFor(t, r.out, "two\n")
	f.starts <- "s"
	p1.Close()
	waitUntil(t, func() bool { return f.calls("s") == 2 }, "second Logs call")
	if got := f.sinceOf("s", 1); !got.Equal(mustParse(t, t2)) {
		t.Errorf("second since = %v, want %s", got, t2)
	}
	go func() {
		p2.Write(stamped(t1, "one"))
		p2.Write(stamped(t2, "two"))
		p2.Write(stamped(t3, "three"))
		p2.Close()
	}()
	waitFor(t, r.out, line(t3, "name-s", "three"))
	out := r.out.String()
	for _, w := range []string{"one\n", "two\n", "three\n"} {
		if n := strings.Count(out, w); n != 1 {
			t.Errorf("%q printed %d times in %q", w, n, out)
		}
	}
	r.stop(t)
}

func TestRunStoppedStartsLater(t *testing.T) {
	f := newFake()
	f.stopped = []string{"s"}
	p1, p2 := f.pipe("s"), f.pipe("s")
	r := start(t, f)
	p1.Write(stamped(t1, "one"))
	p1.Write(stamped(t2, "two"))
	p1.Close()
	waitFor(t, r.out, "container \"name-s\" stopped\n")
	f.starts <- "s"
	waitUntil(t, func() bool { return f.calls("s") == 2 }, "second Logs call")
	if got := f.sinceOf("s", 1); !got.Equal(mustParse(t, t2)) {
		t.Errorf("second since = %v, want %s", got, t2)
	}
	go func() {
		p2.Write(stamped(t1, "one"))
		p2.Write(stamped(t2, "two"))
		p2.Write(stamped(t3, "three"))
	}()
	waitFor(t, r.out, line(t3, "name-s", "three"))
	out := r.out.String()
	for _, w := range []string{"one\n", "two\n", "three\n"} {
		if n := strings.Count(out, w); n != 1 {
			t.Errorf("%q printed %d times in %q", w, n, out)
		}
	}
	r.stop(t)
}

func TestRunStoppedListError(t *testing.T) {
	f := newFake()
	f.running = []string{"a"}
	f.stopErr = errors.New("boom")
	f.pipe("a")
	r := start(t, f)
	select {
	case err := <-r.done:
		if err == nil || !strings.Contains(err.Error(), "listing stopped containers") {
			t.Fatalf("Run error = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not return")
	}
	f.mu.Lock()
	ctx := f.startsCtx
	f.mu.Unlock()
	if ctx.Err() == nil {
		t.Error("the events context was not cancelled")
	}
	if n := f.calls("a"); n != 0 {
		t.Errorf("Logs(a) calls = %d, want 0", n)
	}
}

func TestRunStoppedReadError(t *testing.T) {
	f := newFake()
	f.stopped = []string{"s"}
	p := f.pipe("s")
	r := startWith(t, f, fixedWait(time.Millisecond))
	p.CloseWithError(errors.New("read failed"))
	waitUntil(t, func() bool { return strings.Contains(r.errOut.String(), "(trying again)") }, "error line")
	time.Sleep(100 * time.Millisecond)
	if n := strings.Count(r.errOut.String(), `agent: container "s": `); n != 1 {
		t.Errorf("%d error lines in %q", n, r.errOut.String())
	}
	if n := f.calls("s"); n != 1 {
		t.Errorf("Logs(s) calls = %d, want 1", n)
	}
	r.notReturned(t)
	r.stop(t)
}
