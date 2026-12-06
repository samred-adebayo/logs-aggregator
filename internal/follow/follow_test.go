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
)

type fakeSource struct {
	r        io.ReadCloser
	err      error
	name     string
	nameErr  error
	logsCall bool
}

func (f *fakeSource) Name(ctx context.Context, container string) (string, error) {
	if f.nameErr != nil {
		return "", f.nameErr
	}
	return f.name, nil
}

func (f *fakeSource) Logs(ctx context.Context, container string) (io.ReadCloser, error) {
	f.logsCall = true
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
	go func() { done <- Follow(ctx, src, name, out) }()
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
	err := Follow(context.Background(), &fakeSource{name: "web", r: io.NopCloser(bytes.NewReader(data))}, "c1", &out)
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
	done := start(context.Background(), &fakeSource{name: "web", r: pr}, "c1", out)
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
	done := start(ctx, &fakeSource{name: "web", r: pr}, "c1", out)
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
	done := start(ctx, &fakeSource{name: "web", r: pr}, "c1", out)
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
	err := Follow(context.Background(), &fakeSource{err: errors.New("No such container: nope")}, "nope", &out)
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
	err := Follow(context.Background(), &fakeSource{r: io.NopCloser(bytes.NewReader(data))}, "c1", &out)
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
	err := Follow(context.Background(), &fakeSource{name: "web", r: io.NopCloser(bytes.NewReader(data))}, "c1", &out)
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
	err := Follow(context.Background(), &fakeSource{name: "web", r: io.NopCloser(bytes.NewReader(data))}, "c1", &out)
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
	err := Follow(context.Background(), &fakeSource{name: "web", r: io.NopCloser(bytes.NewReader(stamped(1, ts1, "hi")))}, "3f2a9c", &out)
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
	err := Follow(context.Background(), &fakeSource{name: "web", r: io.NopCloser(bytes.NewReader(data))}, "c1", &out)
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
	err := Follow(context.Background(), src, "nope", &out)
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
	err := Follow(context.Background(), &fakeSource{name: "web", r: io.NopCloser(bytes.NewReader(frame(1, "hello\n")))}, "c1", &out)
	if err == nil || !strings.Contains(err.Error(), `"c1"`) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(out.String(), "stopped") {
		t.Errorf("out = %q", out.String())
	}
}
