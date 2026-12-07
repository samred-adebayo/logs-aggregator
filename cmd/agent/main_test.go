package main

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
	r      io.ReadCloser
	err    error
	ids    []string
	runErr error
}

func (f *fakeSource) Running(ctx context.Context) ([]string, error) { return f.ids, f.runErr }

func (f *fakeSource) Starts(ctx context.Context) (<-chan string, <-chan error) {
	return make(chan string), make(chan error, 1)
}

func (f *fakeSource) Name(ctx context.Context, container string) (string, error) {
	return "web", nil
}

func (f *fakeSource) Logs(ctx context.Context, container string, since time.Time) (io.ReadCloser, error) {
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
}
