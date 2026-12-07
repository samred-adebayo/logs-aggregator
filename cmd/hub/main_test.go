package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/hub"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
)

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

func TestParseFlags(t *testing.T) {
	addr, err := parseFlags(nil, io.Discard)
	if err != nil || addr != "127.0.0.1:7070" {
		t.Errorf("default = %q, %v", addr, err)
	}
	addr, err = parseFlags([]string{"-addr", "127.0.0.1:9000"}, io.Discard)
	if err != nil || addr != "127.0.0.1:9000" {
		t.Errorf("addr = %q, %v", addr, err)
	}
	if _, err = parseFlags([]string{"extra"}, io.Discard); err == nil {
		t.Error("extra arg: no error")
	}
}

// startHub runs the hub on a free port and returns its address.
func startHub(t *testing.T, out, errb *safeBuf) (addr string, cancel context.CancelFunc, codes chan int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	codes = make(chan int, 1)
	go func() { codes <- run(ctx, []string{"-addr", "127.0.0.1:0"}, out, errb) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s := errb.String()
		if i := strings.Index(s, "listening on "); i >= 0 && strings.Contains(s[i:], "\n") {
			rest := s[i+len("listening on "):]
			return strings.TrimSpace(rest[:strings.Index(rest, "\n")]), cancel, codes
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("hub never listened")
	return
}

func TestRunPrintsLines(t *testing.T) {
	var out, errb safeBuf
	addr, _, _ := startHub(t, &out, &errb)
	c, err := hub.Dial(context.Background(), addr, func() {})
	if err != nil {
		t.Fatal(err)
	}
	l1 := logline.Line{Time: time.Date(2001, 2, 3, 4, 5, 6, 7, time.UTC), Container: "web", Stream: logstream.Stdout, Text: "hello"}
	l2 := logline.Line{Time: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC), Container: "db", Stream: logstream.Stderr, Text: "boom"}
	c.Send(l1)
	c.Send(l2)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	want := string(logline.Format(l1)) + string(logline.Format(l2))
	if got := out.String(); got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}

func TestRunCancel(t *testing.T) {
	var out, errb safeBuf
	addr, cancel, codes := startHub(t, &out, &errb)
	c, err := hub.Dial(context.Background(), addr, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	cancel()
	select {
	case code := <-codes:
		if code != 0 {
			t.Errorf("code = %d", code)
		}
	case <-time.After(time.Second):
		t.Fatal("run did not return within 1s")
	}
}

func TestRunListenError(t *testing.T) {
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer lis.Close()
	var out, errb safeBuf
	code := run(context.Background(), []string{"-addr", lis.Addr().String()}, &out, &errb)
	s := errb.String()
	if code != 1 || !strings.HasPrefix(s, "hub: ") || strings.Count(s, "\n") != 1 {
		t.Errorf("code = %d, stderr = %q", code, s)
	}
}

func TestRunLoopback(t *testing.T) {
	for _, addr := range []string{":7070", "0.0.0.0:7070"} {
		var out, errb safeBuf
		if code := run(context.Background(), []string{"-addr", addr}, &out, &errb); code != 2 {
			t.Errorf("%s: code = %d", addr, code)
		}
		if strings.Count(errb.String(), "\n") != 1 {
			t.Errorf("%s: stderr = %q", addr, errb.String())
		}
	}
}
