package hub

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
	"github.com/samred-adebayo/logs-aggregator/proto/logsv1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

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

type blockSink struct{}

func (blockSink) Send(logline.Line) error { select {} }

type safeBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

// startServer serves on a loopback port and returns its address and a stop
// function that cancels the server and waits for Serve to return.
func startServer(t *testing.T, sink logline.Sink) (string, func()) {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, lis, sink, &safeBuf{}) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("Serve did not return")
			}
		})
	}
	t.Cleanup(stop)
	return lis.Addr().String(), stop
}

func TestConvertRoundTrip(t *testing.T) {
	ts := time.Date(2001, 2, 3, 4, 5, 6, 7, time.UTC)
	for _, st := range []logstream.Stream{logstream.Stdout, logstream.Stderr} {
		for _, text := range []string{"\xff\xfe raw", "", "a\rb", "héllo — 日本", " two  spaces"} {
			l := logline.Line{Time: ts, Container: "web", Stream: st, Text: text}
			got, err := FromProto(ToProto(l))
			if err != nil {
				t.Fatal(err)
			}
			if !got.Time.Equal(l.Time) || got.Time.Nanosecond() != 7 || got.Container != l.Container ||
				got.Stream != l.Stream || got.Text != l.Text {
				t.Errorf("round trip of %+v = %+v", l, got)
			}
		}
	}
}

func TestConvertRoundTripAttributes(t *testing.T) {
	ts := time.Date(2001, 2, 3, 4, 5, 6, 7, time.UTC)
	for name, l := range map[string]logline.Line{
		"full": {Time: ts, Container: "web", Stream: logstream.Stdout, Text: "x", Host: "vps-1",
			ContainerID: strings.Repeat("ab", 32), Image: "myapp:1.4", ComposeProject: "shop", ComposeService: "web"},
		"empty": {Time: ts, Container: "web", Stream: logstream.Stderr, Text: "x"},
	} {
		got, err := FromProto(ToProto(l))
		if err != nil {
			t.Fatal(err)
		}
		if got.Host != l.Host || got.ContainerID != l.ContainerID || got.Image != l.Image ||
			got.ComposeProject != l.ComposeProject || got.ComposeService != l.ComposeService {
			t.Errorf("%s: round trip of %+v = %+v", name, l, got)
		}
	}
}

func TestFromProtoOldAgent(t *testing.T) {
	old := &logsv1.Line{Time: timestamppb.New(time.Unix(1, 0)), Container: "web", Stream: logsv1.Stream_STREAM_STDOUT, Text: []byte("hi")}
	b, err := proto.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	var p logsv1.Line
	if err := proto.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	got, err := FromProto(&p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Host != "" || got.ContainerID != "" || got.Image != "" || got.ComposeProject != "" || got.ComposeService != "" {
		t.Errorf("old agent line = %+v, want empty attributes", got)
	}
}

func TestLineFieldNumbers(t *testing.T) {
	fields := (&logsv1.Line{}).ProtoReflect().Descriptor().Fields()
	want := map[string]struct {
		n    int
		kind protoreflect.Kind
	}{
		"time": {1, protoreflect.MessageKind}, "container": {2, protoreflect.StringKind},
		"stream": {3, protoreflect.EnumKind}, "text": {4, protoreflect.BytesKind},
		"host": {5, protoreflect.StringKind}, "container_id": {6, protoreflect.StringKind},
		"image": {7, protoreflect.StringKind}, "compose_project": {8, protoreflect.StringKind},
		"compose_service": {9, protoreflect.StringKind},
	}
	for name, w := range want {
		f := fields.ByName(protoreflect.Name(name))
		if f == nil {
			t.Errorf("field %s missing", name)
			continue
		}
		if int(f.Number()) != w.n || f.Kind() != w.kind {
			t.Errorf("field %s = %d %v, want %d %v", name, f.Number(), f.Kind(), w.n, w.kind)
		}
	}
}

func TestFromProtoRejects(t *testing.T) {
	ts := timestamppb.New(time.Unix(1, 0))
	for name, l := range map[string]*logsv1.Line{
		"nil time":    {Stream: logsv1.Stream_STREAM_STDOUT},
		"unspecified": {Time: ts, Stream: logsv1.Stream_STREAM_UNSPECIFIED},
		"stream 7":    {Time: ts, Stream: logsv1.Stream(7)},
	} {
		if _, err := FromProto(l); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestServeReceivesInOrder(t *testing.T) {
	var col collector
	addr, _ := startServer(t, &col)
	c, err := Dial(context.Background(), addr, func() {})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 1000; i++ {
		l := logline.Line{Time: time.Unix(1000, int64(i)), Container: "web", Stream: logstream.Stdout, Text: fmt.Sprint(i)}
		if err := c.Send(l); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	got := col.get()
	if len(got) != 1000 {
		t.Fatalf("got %d lines", len(got))
	}
	for i, l := range got {
		if l.Text != fmt.Sprint(i) || l.Time.Nanosecond() != i {
			t.Fatalf("line %d = %+v", i, l)
		}
	}
}

func TestServeRejectsBadLine(t *testing.T) {
	var col collector
	addr, _ := startServer(t, &col)
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := logsv1.NewHubClient(conn).Push(ctx)
	if err != nil {
		t.Fatal(err)
	}
	s.Send(&logsv1.Line{Container: "x", Stream: logsv1.Stream_STREAM_STDOUT})
	_, err = s.CloseAndRecv()
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("err = %v", err)
	}
	if n := len(col.get()); n != 0 {
		t.Errorf("sink got %d lines", n)
	}
}

func TestServeStop(t *testing.T) {
	addr, stop := startServer(t, &collector{})
	c, err := Dial(context.Background(), addr, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	returned := make(chan struct{})
	go func() { stop(); close(returned) }()
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("Serve did not return within 1s")
	}
}

func TestServeTwoAgents(t *testing.T) {
	var buf safeBuf
	addr, _ := startServer(t, logline.NewPrinter(&buf))
	var wg sync.WaitGroup
	for a := 0; a < 2; a++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := Dial(context.Background(), addr, func() {})
			if err != nil {
				t.Error(err)
				return
			}
			for i := 0; i < 200; i++ {
				c.Send(logline.Line{Time: time.Unix(1, 0), Container: fmt.Sprint("c", a), Stream: logstream.Stdout, Text: strings.Repeat("z", 100)})
			}
			if err := c.Close(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	buf.mu.Lock()
	defer buf.mu.Unlock()
	lines := strings.Split(strings.TrimSuffix(buf.b.String(), "\n"), "\n")
	if len(lines) != 400 {
		t.Fatalf("%d lines", len(lines))
	}
	for _, l := range lines {
		if l != "1970-01-01T00:00:01.000000000Z c0 [stdout] "+strings.Repeat("z", 100) &&
			l != "1970-01-01T00:00:01.000000000Z c1 [stdout] "+strings.Repeat("z", 100) {
			t.Fatalf("bad line %q", l)
		}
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

func TestDialUnreachable(t *testing.T) {
	addr := closedAddr(t)
	start := time.Now()
	_, err := Dial(context.Background(), addr, func() {})
	if err == nil || !strings.Contains(err.Error(), addr) {
		t.Fatalf("err = %v", err)
	}
	if d := time.Since(start); d > 6*time.Second {
		t.Errorf("took %v", d)
	}
}

func TestClientLost(t *testing.T) {
	addr, stop := startServer(t, &collector{})
	var fails atomic.Int32
	c, err := Dial(context.Background(), addr, func() { fails.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	stop()
	l := logline.Line{Time: time.Unix(1, 0), Container: "web", Stream: logstream.Stdout, Text: "x"}
	var sendErr error
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if sendErr = c.Send(l); sendErr != nil {
			break
		}
	}
	if sendErr == nil {
		t.Fatal("Send never failed")
	}
	if e := c.Err(); e == nil || !strings.Contains(e.Error(), addr) {
		t.Errorf("Err = %v", e)
	}
	c.Send(l)
	if n := fails.Load(); n != 1 {
		t.Errorf("onFail called %d times", n)
	}
}

func TestClientCloseOnCancel(t *testing.T) {
	addr, _ := startServer(t, blockSink{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, err := Dial(ctx, addr, func() {})
	if err != nil {
		t.Fatal(err)
	}
	big := logline.Line{Time: time.Unix(1, 0), Container: "web", Stream: logstream.Stdout, Text: strings.Repeat("a", 1<<20)}
	blocked := make(chan struct{})
	sent := make(chan error, 1)
	go func() {
		for {
			done := make(chan error, 1)
			go func() { done <- c.Send(big) }()
			select {
			case err := <-done:
				if err != nil {
					sent <- err
					return
				}
			case <-time.After(500 * time.Millisecond):
				close(blocked)
				sent <- <-done
				return
			}
		}
	}()
	select {
	case <-blocked:
	case err := <-sent:
		t.Fatalf("Send failed before blocking: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("Send never blocked")
	}
	cancel()
	select {
	case <-sent:
	case <-time.After(2 * time.Second):
		t.Fatal("Send still blocked after cancel")
	}
	closed := make(chan struct{})
	go func() { c.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("Close took over 1s")
	}
	if err := c.Err(); err != nil {
		t.Errorf("Err = %v", err)
	}
}

func TestIsLoopback(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:7070": true, "localhost:1": true, "[::1]:7070": true, "127.5.6.7:1": true,
		":7070": false, "0.0.0.0:7070": false, "192.168.1.2:7070": false, "example.com:7070": false,
		"127.0.0.1": false, "": false,
	} {
		if got := IsLoopback(addr); got != want {
			t.Errorf("IsLoopback(%q) = %v", addr, got)
		}
	}
}
