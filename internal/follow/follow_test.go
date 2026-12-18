package follow

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
)

type fakeSource struct {
	r        io.ReadCloser
	err      error
	info     logline.ContainerInfo
	nameErr  error
	logsCall bool
	sinces   []time.Time
}

func (f *fakeSource) Inspect(ctx context.Context, container string) (logline.ContainerInfo, error) {
	if f.nameErr != nil {
		return logline.ContainerInfo{}, f.nameErr
	}
	return f.info, nil
}

func (f *fakeSource) Logs(ctx context.Context, container string, since time.Time) (io.ReadCloser, error) {
	f.logsCall = true
	f.sinces = append(f.sinces, since)
	if f.err != nil {
		return nil, f.err
	}
	return f.r, nil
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

const (
	ts1 = "2026-12-06T14:50:39.529588123Z"
	ts2 = "2001-02-03T04:05:06.000000007Z"
)

func stamped(stream byte, ts, text string) []byte {
	return frame(stream, ts+" "+text+"\n")
}

func waitFor(t *testing.T, out *safeBuf, want string) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(out.String(), want) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("output %q never contained %q", out.String(), want)
}

func start(ctx context.Context, src LogSource, name string, out io.Writer) <-chan error {
	done := make(chan error, 1)
	go func() { done <- Follow(ctx, src, name, logline.NewPrinter(out), out) }()
	return done
}

func result(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(time.Second):
		t.Fatal("Follow did not return within 1s")
		return nil
	}
}

func TestFollowPrintsLinesThenStopped(t *testing.T) {
	data := append(stamped(1, ts1, "out-1"), stamped(2, ts1, "err-1")...)
	var out bytes.Buffer
	err := Follow(context.Background(), &fakeSource{info: logline.ContainerInfo{Name: "web"}, r: io.NopCloser(bytes.NewReader(data))}, "c1", logline.NewPrinter(&out), &out)
	if err != nil {
		t.Fatal(err)
	}
	want := ts1 + " web [stdout] out-1\n" + ts1 + " web [stderr] err-1\ncontainer \"c1\" stopped\n"
	if out.String() != want {
		t.Errorf("out = %q, want %q", out.String(), want)
	}
}

func TestFollowPrintsBeforeNextLine(t *testing.T) {
	pr, pw := io.Pipe()
	out := &safeBuf{}
	done := start(context.Background(), &fakeSource{info: logline.ContainerInfo{Name: "web"}, r: pr}, "c1", out)
	pw.Write(stamped(1, ts1, "one"))
	waitFor(t, out, "web [stdout] one\n")
	pw.Write(stamped(1, ts1, "two"))
	pw.Close()
	if err := result(t, done); err != nil {
		t.Fatal(err)
	}
	want := ts1 + " web [stdout] one\n" + ts1 + " web [stdout] two\ncontainer \"c1\" stopped\n"
	if out.String() != want {
		t.Errorf("out = %q, want %q", out.String(), want)
	}
}

func TestFollowCancelIdle(t *testing.T) {
	pr, _ := io.Pipe()
	out := &safeBuf{}
	ctx, cancel := context.WithCancel(context.Background())
	done := start(ctx, &fakeSource{info: logline.ContainerInfo{Name: "web"}, r: pr}, "c1", out)
	time.Sleep(20 * time.Millisecond)
	cancel()
	if err := result(t, done); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "stopped") {
		t.Errorf("out = %q", out.String())
	}
}

func TestFollowCancelAfterLines(t *testing.T) {
	pr, pw := io.Pipe()
	out := &safeBuf{}
	ctx, cancel := context.WithCancel(context.Background())
	done := start(ctx, &fakeSource{info: logline.ContainerInfo{Name: "web"}, r: pr}, "c1", out)
	pw.Write(stamped(1, ts1, "a"))
	pw.Write(stamped(2, ts1, "b"))
	waitFor(t, out, "web [stderr] b\n")
	cancel()
	if err := result(t, done); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), ts1+" web [stdout] a\n"+ts1+" web [stderr] b\n"; got != want {
		t.Errorf("out = %q, want %q", got, want)
	}
}

func TestFollowSourceError(t *testing.T) {
	var out bytes.Buffer
	err := Follow(context.Background(), &fakeSource{err: errors.New("No such container: nope")}, "nope", logline.NewPrinter(&out), &out)
	if err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Fatalf("err = %v", err)
	}
	if out.Len() != 0 {
		t.Errorf("out = %q", out.String())
	}
}

func TestFollowTruncatedStream(t *testing.T) {
	data := frame(1, "0123456789")[:8+3]
	var out bytes.Buffer
	err := Follow(context.Background(), &fakeSource{r: io.NopCloser(bytes.NewReader(data))}, "c1", logline.NewPrinter(&out), &out)
	if err == nil || !strings.Contains(err.Error(), `"c1"`) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(out.String(), "stopped") {
		t.Errorf("out = %q", out.String())
	}
}

func TestFollowFormat(t *testing.T) {
	data := append(stamped(2, ts1, "boom"), stamped(1, ts2, "...")...)
	var out bytes.Buffer
	err := Follow(context.Background(), &fakeSource{info: logline.ContainerInfo{Name: "web"}, r: io.NopCloser(bytes.NewReader(data))}, "c1", logline.NewPrinter(&out), &out)
	if err != nil {
		t.Fatal(err)
	}
	want := "2026-12-06T14:50:39.529588123Z web [stderr] boom\n" +
		"2001-02-03T04:05:06.000000007Z web [stdout] ...\n" +
		"container \"c1\" stopped\n"
	if out.String() != want {
		t.Errorf("out = %q, want %q", out.String(), want)
	}
}

func TestFollowOffsetAndShortFraction(t *testing.T) {
	data := stamped(1, "2026-12-06T16:50:39.5+02:00", "x")
	var out bytes.Buffer
	err := Follow(context.Background(), &fakeSource{info: logline.ContainerInfo{Name: "web"}, r: io.NopCloser(bytes.NewReader(data))}, "c1", logline.NewPrinter(&out), &out)
	if err != nil {
		t.Fatal(err)
	}
	want := "2026-12-06T14:50:39.500000000Z web [stdout] x\ncontainer \"c1\" stopped\n"
	if out.String() != want {
		t.Errorf("out = %q, want %q", out.String(), want)
	}
}

func TestFollowPrintsNameNotArg(t *testing.T) {
	var out bytes.Buffer
	err := Follow(context.Background(), &fakeSource{info: logline.ContainerInfo{Name: "web"}, r: io.NopCloser(bytes.NewReader(stamped(1, ts1, "hi")))}, "3f2a9c", logline.NewPrinter(&out), &out)
	if err != nil {
		t.Fatal(err)
	}
	want := ts1 + " web [stdout] hi\ncontainer \"3f2a9c\" stopped\n"
	if out.String() != want {
		t.Errorf("out = %q, want %q", out.String(), want)
	}
	if strings.Contains(strings.SplitN(out.String(), "\n", 2)[0], "3f2a9c") {
		t.Errorf("log line shows the argument: %q", out.String())
	}
}

func TestFollowTimestampInText(t *testing.T) {
	data := stamped(1, ts1, "2025-01-01T00:00:00Z INFO hi")
	var out bytes.Buffer
	err := Follow(context.Background(), &fakeSource{info: logline.ContainerInfo{Name: "web"}, r: io.NopCloser(bytes.NewReader(data))}, "c1", logline.NewPrinter(&out), &out)
	if err != nil {
		t.Fatal(err)
	}
	want := ts1 + " web [stdout] 2025-01-01T00:00:00Z INFO hi\ncontainer \"c1\" stopped\n"
	if out.String() != want {
		t.Errorf("out = %q, want %q", out.String(), want)
	}
}

func TestFollowNameError(t *testing.T) {
	var out bytes.Buffer
	src := &fakeSource{nameErr: errors.New("No such container: nope")}
	err := Follow(context.Background(), src, "nope", logline.NewPrinter(&out), &out)
	if err == nil || !strings.Contains(err.Error(), `"nope"`) {
		t.Fatalf("err = %v", err)
	}
	if out.Len() != 0 {
		t.Errorf("out = %q", out.String())
	}
	if src.logsCall {
		t.Error("Logs was called after Name failed")
	}
}

func TestFollowBadTimestamp(t *testing.T) {
	var out bytes.Buffer
	err := Follow(context.Background(), &fakeSource{info: logline.ContainerInfo{Name: "web"}, r: io.NopCloser(bytes.NewReader(frame(1, "hello\n")))}, "c1", logline.NewPrinter(&out), &out)
	if err == nil || !strings.Contains(err.Error(), `"c1"`) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(out.String(), "stopped") {
		t.Errorf("out = %q", out.String())
	}
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

const (
	r1 = "2001-02-03T04:05:01.000000000Z"
	r2 = "2001-02-03T04:05:02.000000000Z"
	r3 = "2001-02-03T04:05:03.000000000Z"
)

func TestStreamResume(t *testing.T) {
	t2, t3 := mustTime(t, r2), mustTime(t, r3)
	line := func(ts, text string) string { return ts + " web [stdout] " + text + "\n" }
	tests := []struct {
		name    string
		from    Position
		in      [][]byte
		want    string
		wantPos Position
	}{
		{"from zero", Position{}, [][]byte{stamped(1, r1, "a"), stamped(1, r2, "b")},
			line(r1, "a") + line(r2, "b"), Position{t2, 1}},
		{"skip earlier", Position{t2, 1}, [][]byte{stamped(1, r1, "a"), stamped(1, r2, "b"), stamped(1, r3, "c")},
			line(r3, "c"), Position{t3, 1}},
		{"equal timestamps", Position{t2, 2}, [][]byte{stamped(1, r2, "a"), stamped(1, r2, "b"), stamped(1, r2, "c"), stamped(1, r3, "d")},
			line(r2, "c") + line(r3, "d"), Position{t3, 1}},
		{"nothing new", Position{t2, 1}, [][]byte{stamped(1, r1, "a"), stamped(1, r2, "b")},
			"", Position{t2, 1}},
		{"out of order", Position{}, [][]byte{stamped(1, r3, "a"), stamped(1, r2, "b")},
			line(r3, "a") + line(r2, "b"), Position{t3, 1}},
		{"equal after print", Position{t2, 1}, [][]byte{stamped(1, r2, "a"), stamped(1, r2, "b")},
			line(r2, "b"), Position{t2, 2}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			src := &fakeSource{r: io.NopCloser(bytes.NewReader(bytes.Join(tc.in, nil)))}
			pos, err := Stream(context.Background(), src, "c1", logline.ContainerInfo{Name: "web"}, tc.from, logline.NewPrinter(&out))
			if err != nil {
				t.Fatal(err)
			}
			if out.String() != tc.want {
				t.Errorf("out = %q, want %q", out.String(), tc.want)
			}
			if !pos.Time.Equal(tc.wantPos.Time) || pos.Seen != tc.wantPos.Seen {
				t.Errorf("pos = %v, want %v", pos, tc.wantPos)
			}
		})
	}
}

func TestStreamSinceSent(t *testing.T) {
	t2 := mustTime(t, r2)
	for _, from := range []Position{{}, {t2, 3}} {
		src := &fakeSource{r: io.NopCloser(bytes.NewReader(nil))}
		var out bytes.Buffer
		if _, err := Stream(context.Background(), src, "c1", logline.ContainerInfo{Name: "web"}, from, logline.NewPrinter(&out)); err != nil {
			t.Fatal(err)
		}
		if len(src.sinces) != 1 || !src.sinces[0].Equal(from.Time) {
			t.Errorf("sinces = %v, want [%v]", src.sinces, from.Time)
		}
	}
}

type recWriter struct{ writes []string }

func (w *recWriter) Write(p []byte) (int, error) {
	w.writes = append(w.writes, string(p))
	return len(p), nil
}

func TestStreamOneWritePerLine(t *testing.T) {
	data := bytes.Join([][]byte{stamped(1, r1, "a"), stamped(2, r2, "b"), stamped(1, r3, "c")}, nil)
	w := &recWriter{}
	src := &fakeSource{r: io.NopCloser(bytes.NewReader(data))}
	if _, err := Stream(context.Background(), src, "c1", logline.ContainerInfo{Name: "web"}, Position{}, logline.NewPrinter(w)); err != nil {
		t.Fatal(err)
	}
	if len(w.writes) != 3 {
		t.Fatalf("writes = %q", w.writes)
	}
	for _, s := range w.writes {
		if !strings.HasSuffix(s, "\n") || strings.Count(s, "\n") != 1 {
			t.Errorf("write = %q", s)
		}
	}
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

func TestStreamCarriesContainerInfo(t *testing.T) {
	info := logline.ContainerInfo{Name: "web", ID: "3f2a" + strings.Repeat("0", 60), Image: "myapp:1.4", ComposeProject: "shop", ComposeService: "web"}
	data := append(stamped(1, ts1, "one"), stamped(2, ts2, "two")...)
	var col collectSink
	src := &fakeSource{r: io.NopCloser(bytes.NewReader(data))}
	if _, err := Stream(context.Background(), src, "c1", info, Position{}, &col); err != nil {
		t.Fatal(err)
	}
	if len(col.lines) != 2 {
		t.Fatalf("got %d lines", len(col.lines))
	}
	for _, l := range col.lines {
		if l.Container != info.Name || l.ContainerID != info.ID || l.Image != info.Image ||
			l.ComposeProject != info.ComposeProject || l.ComposeService != info.ComposeService || l.Host != "" {
			t.Errorf("line = %+v", l)
		}
	}

	var col2 collectSink
	var out bytes.Buffer
	src = &fakeSource{info: info, r: io.NopCloser(bytes.NewReader(stamped(1, ts1, "one")))}
	if err := Follow(context.Background(), src, "web", &col2, &out); err != nil {
		t.Fatal(err)
	}
	if len(col2.lines) != 1 || col2.lines[0].ContainerID != info.ID {
		t.Errorf("Follow lines = %+v", col2.lines)
	}
}

func streamLines(t *testing.T, from Position, in ...[]byte) []logline.Line {
	t.Helper()
	var col collectSink
	src := &fakeSource{r: io.NopCloser(bytes.NewReader(bytes.Join(in, nil)))}
	if _, err := Stream(context.Background(), src, "c1", logline.ContainerInfo{Name: "web"}, from, &col); err != nil {
		t.Fatal(err)
	}
	return col.lines
}

func occNumbers(ls []logline.Line) []uint32 {
	var o []uint32
	for _, l := range ls {
		o = append(o, l.Occurrence)
	}
	return o
}

func TestStreamOccurrence(t *testing.T) {
	eq := func(got, want []uint32) bool {
		if len(got) != len(want) {
			return false
		}
		for i := range got {
			if got[i] != want[i] {
				return false
			}
		}
		return true
	}
	t.Run("twins", func(t *testing.T) {
		got := occNumbers(streamLines(t, Position{},
			stamped(1, r1, "a"), stamped(1, r1, "a"), stamped(1, r1, "b"), stamped(1, r1, "a"), stamped(1, r2, "a")))
		if want := []uint32{1, 2, 1, 3, 1}; !eq(got, want) {
			t.Errorf("occurrences = %v, want %v", got, want)
		}
	})
	t.Run("streams count apart", func(t *testing.T) {
		got := occNumbers(streamLines(t, Position{},
			stamped(1, r1, "a"), stamped(2, r1, "a"), stamped(1, r1, "a"), stamped(2, r1, "a")))
		if want := []uint32{1, 1, 2, 2}; !eq(got, want) {
			t.Errorf("occurrences = %v, want %v", got, want)
		}
	})
	t.Run("resume gives the same numbers", func(t *testing.T) {
		in := [][]byte{stamped(1, r1, "a"), stamped(1, r2, "a"), stamped(1, r2, "a"), stamped(1, r3, "a")}
		all := streamLines(t, Position{}, in...)
		if want := []uint32{1, 1, 2, 1}; !eq(occNumbers(all), want) {
			t.Fatalf("occurrences = %v, want %v", occNumbers(all), want)
		}
		// Resume after the first r2 line: the twin is still number 2.
		got := streamLines(t, Position{mustTime(t, r2), 1}, in[1:]...)
		if want := []uint32{2, 1}; !eq(occNumbers(got), want) {
			t.Errorf("resumed occurrences = %v, want %v", occNumbers(got), want)
		}
	})
	t.Run("interleaved streams out of time order", func(t *testing.T) {
		got := streamLines(t, Position{},
			stamped(1, r2, "a"), stamped(2, r1, "a"), stamped(2, r1, "a"), stamped(1, r2, "a"), stamped(2, r3, "a"), stamped(1, r3, "a"))
		if want := []uint32{1, 1, 2, 2, 1, 1}; !eq(occNumbers(got), want) {
			t.Errorf("occurrences = %v, want %v", occNumbers(got), want)
		}
	})
}

// fakeResumer answers FollowFrom's question and records how it was asked.
type fakeResumer struct {
	src     *fakeSource
	answer  time.Time
	err     error
	entered chan struct{} // closed when the question arrives, if not nil
	gate    bool          // wait for ctx to end before answering

	mu     sync.Mutex
	asked  []logline.ContainerInfo
	logsAt []int
}

func (f *fakeResumer) ResumeFrom(ctx context.Context, info logline.ContainerInfo) (time.Time, error) {
	f.mu.Lock()
	f.asked = append(f.asked, info)
	if f.src != nil {
		f.logsAt = append(f.logsAt, len(f.src.sinces))
	}
	f.mu.Unlock()
	if f.entered != nil {
		close(f.entered)
	}
	if f.gate {
		<-ctx.Done()
		return time.Time{}, ctx.Err()
	}
	return f.answer, f.err
}

func TestFollowFromResumes(t *testing.T) {
	t2, t3 := mustTime(t, r2), mustTime(t, r3)
	fmtT := func(v time.Time) string { return v.UTC().Format(time.RFC3339Nano) }
	data := bytes.Join([][]byte{
		stamped(1, fmtT(t2.Add(-time.Nanosecond)), "before"),
		stamped(1, fmtT(t2), "at-bound"),
		stamped(1, fmtT(t2.Add(500*time.Millisecond)), "between"),
		stamped(1, fmtT(t3), "answer"),
	}, nil)
	src := &fakeSource{info: logline.ContainerInfo{Name: "web"}, r: io.NopCloser(bytes.NewReader(data))}
	var out bytes.Buffer
	err := FollowFrom(context.Background(), src, "c1", &fakeResumer{src: src, answer: t3}, logline.NewPrinter(&out), &out)
	if err != nil {
		t.Fatal(err)
	}
	if len(src.sinces) != 1 || !src.sinces[0].Equal(t2) {
		t.Errorf("sinces = %v, want [%v]", src.sinces, t2)
	}
	line := func(ts, text string) string { return ts + " web [stdout] " + text + "\n" }
	want := line(r2, "at-bound") + line("2001-02-03T04:05:02.500000000Z", "between") + line(r3, "answer") + "container \"c1\" stopped\n"
	if out.String() != want {
		t.Errorf("out = %q, want %q", out.String(), want)
	}
}

func TestFollowFromZeroAnswer(t *testing.T) {
	data := append(stamped(1, r1, "a"), stamped(1, r2, "b")...)
	src := &fakeSource{info: logline.ContainerInfo{Name: "web"}, r: io.NopCloser(bytes.NewReader(data))}
	var col collectSink
	var out bytes.Buffer
	if err := FollowFrom(context.Background(), src, "c1", &fakeResumer{src: src}, &col, &out); err != nil {
		t.Fatal(err)
	}
	if len(src.sinces) != 1 || !src.sinces[0].IsZero() {
		t.Errorf("sinces = %v, want [zero]", src.sinces)
	}
	if len(col.lines) != 2 {
		t.Errorf("lines = %d, want 2", len(col.lines))
	}
}

func TestFollowFromNilResumer(t *testing.T) {
	data := append(stamped(1, ts1, "out-1"), stamped(2, ts1, "err-1")...)
	src := &fakeSource{info: logline.ContainerInfo{Name: "web"}, r: io.NopCloser(bytes.NewReader(data))}
	var out bytes.Buffer
	if err := FollowFrom(context.Background(), src, "c1", nil, logline.NewPrinter(&out), &out); err != nil {
		t.Fatal(err)
	}
	if len(src.sinces) != 1 || !src.sinces[0].IsZero() {
		t.Errorf("sinces = %v, want [zero]", src.sinces)
	}
	want := ts1 + " web [stdout] out-1\n" + ts1 + " web [stderr] err-1\ncontainer \"c1\" stopped\n"
	if out.String() != want {
		t.Errorf("out = %q, want %q", out.String(), want)
	}
}

func TestFollowFromAsksWithInfo(t *testing.T) {
	info := logline.ContainerInfo{Name: "web", ID: "3f2a" + strings.Repeat("0", 60)}
	src := &fakeSource{info: info, r: io.NopCloser(bytes.NewReader(nil))}
	res := &fakeResumer{src: src}
	var out bytes.Buffer
	if err := FollowFrom(context.Background(), src, "c1", res, logline.NewPrinter(&out), &out); err != nil {
		t.Fatal(err)
	}
	if len(res.asked) != 1 || res.asked[0] != info {
		t.Fatalf("asked = %+v, want once with %+v", res.asked, info)
	}
	if res.logsAt[0] != 0 {
		t.Errorf("Logs had been called %d times when asked", res.logsAt[0])
	}
}

func TestFollowFromInspectError(t *testing.T) {
	src := &fakeSource{nameErr: errors.New("nope")}
	res := &fakeResumer{src: src}
	var out bytes.Buffer
	err := FollowFrom(context.Background(), src, "c1", res, logline.NewPrinter(&out), &out)
	if err == nil || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("err = %v", err)
	}
	if len(res.asked) != 0 {
		t.Errorf("asked = %+v, want none", res.asked)
	}
	if src.logsCall {
		t.Error("Logs was called after Inspect failed")
	}
}

func TestFollowFromResumeError(t *testing.T) {
	src := &fakeSource{info: logline.ContainerInfo{Name: "web"}, r: io.NopCloser(bytes.NewReader(nil))}
	res := &fakeResumer{src: src, err: errors.New("hub on fire")}
	var out bytes.Buffer
	err := FollowFrom(context.Background(), src, "c1", res, logline.NewPrinter(&out), &out)
	if err == nil || !strings.Contains(err.Error(), `"c1"`) || !strings.Contains(err.Error(), "asking the hub where to resume: hub on fire") {
		t.Fatalf("err = %v", err)
	}
	if src.logsCall {
		t.Error("Logs was called after the question failed")
	}
	if out.Len() != 0 {
		t.Errorf("out = %q, want empty", out.String())
	}
}

func TestFollowFromCancelDuringResume(t *testing.T) {
	src := &fakeSource{info: logline.ContainerInfo{Name: "web"}, r: io.NopCloser(bytes.NewReader(nil))}
	res := &fakeResumer{src: src, gate: true, entered: make(chan struct{})}
	out := &safeBuf{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- FollowFrom(ctx, src, "c1", res, logline.NewPrinter(out), out) }()
	select {
	case <-res.entered:
	case <-time.After(time.Second):
		t.Fatal("the resumer was never asked")
	}
	cancel()
	if err := result(t, done); err != nil {
		t.Errorf("err = %v, want nil", err)
	}
	if out.String() != "" {
		t.Errorf("out = %q, want empty", out.String())
	}
	if src.logsCall {
		t.Error("Logs was called")
	}
}

func TestResumePosition(t *testing.T) {
	if got := ResumePosition(time.Time{}); got != (Position{}) {
		t.Errorf("zero gave %+v", got)
	}
	if got := ResumePosition(mustTime(t, r3)); !got.Time.Equal(mustTime(t, r2)) || got.Seen != 0 {
		t.Errorf("r3 gave %+v", got)
	}
	n := mustTime(t, "2026-12-18T09:30:00.123456789Z")
	if got := ResumePosition(n); !got.Time.Equal(n.Add(-time.Second)) || got.Seen != 0 {
		t.Errorf("nanos gave %+v", got)
	}
}
