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
	r   io.ReadCloser
	err error
}

func (f *fakeSource) Logs(ctx context.Context, container string) (io.ReadCloser, error) {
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
	data := append(frame(1, "out-1\n"), frame(2, "err-1\n")...)
	var out bytes.Buffer
	err := Follow(context.Background(), &fakeSource{r: io.NopCloser(bytes.NewReader(data))}, "c1", &out)
	if err != nil {
		t.Fatal(err)
	}
	want := "[stdout] out-1\n[stderr] err-1\ncontainer \"c1\" stopped\n"
	if out.String() != want {
		t.Errorf("out = %q, want %q", out.String(), want)
	}
}

func TestFollowPrintsBeforeNextLine(t *testing.T) {
	pr, pw := io.Pipe()
	out := &safeBuf{}
	done := start(context.Background(), &fakeSource{r: pr}, "c1", out)
	pw.Write(frame(1, "one\n"))
	waitFor(t, out, "[stdout] one\n")
	pw.Write(frame(1, "two\n"))
	pw.Close()
	if err := result(t, done); err != nil {
		t.Fatal(err)
	}
	want := "[stdout] one\n[stdout] two\ncontainer \"c1\" stopped\n"
	if out.String() != want {
		t.Errorf("out = %q, want %q", out.String(), want)
	}
}

func TestFollowCancelIdle(t *testing.T) {
	pr, _ := io.Pipe()
	out := &safeBuf{}
	ctx, cancel := context.WithCancel(context.Background())
	done := start(ctx, &fakeSource{r: pr}, "c1", out)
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
	done := start(ctx, &fakeSource{r: pr}, "c1", out)
	pw.Write(frame(1, "a\n"))
	pw.Write(frame(2, "b\n"))
	waitFor(t, out, "[stderr] b\n")
	cancel()
	if err := result(t, done); err != nil {
		t.Fatal(err)
	}
	if got, want := out.String(), "[stdout] a\n[stderr] b\n"; got != want {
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
