package hub

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/samred-adebayo/logs-aggregator/internal/enroll"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/logstream"
	"github.com/samred-adebayo/logs-aggregator/internal/store"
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

func (s *safeBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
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

// ---- TLS, enrolment and agent keys ----

// countingAgents wraps a real store and counts what the hub asks of it.
type countingAgents struct {
	st      *store.Store
	enrolls atomic.Int32
	lookups atomic.Int32
}

func (c *countingAgents) Enroll(ctx context.Context, tokenHash, keyHash []byte, host string, now time.Time) error {
	c.enrolls.Add(1)
	return c.st.Enroll(ctx, tokenHash, keyHash, host, now)
}

func (c *countingAgents) AgentHost(ctx context.Context, keyHash []byte) (string, error) {
	c.lookups.Add(1)
	return c.st.AgentHost(ctx, keyHash)
}

type tlsHub struct {
	addr   string
	fp     string
	agents *countingAgents
	errs   *safeBuf
	col    *collector
}

func startTLS(t *testing.T) *tlsHub {
	t.Helper()
	dir := t.TempDir()
	cert, fp, err := enroll.LoadOrCreateCert(filepath.Join(dir, "hub.pem"))
	if err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := &tlsHub{fp: fp, addr: lis.Addr().String(), agents: &countingAgents{st: st}, errs: &safeBuf{}, col: &collector{}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ServeTLS(ctx, lis, cert, h.agents, h.col, h.errs) }()
	t.Cleanup(func() {
		cancel()
		<-done
		st.Close()
	})
	return h
}

// token makes a join token and returns its secret.
func (h *tlsHub) token(t *testing.T) string {
	t.Helper()
	_, secret, err := enroll.NewToken(h.fp)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := h.agents.st.AddToken(context.Background(), enroll.Hash(secret), now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	return secret
}

func (h *tlsHub) enrolled(t *testing.T, host string) string {
	t.Helper()
	key, err := Enroll(context.Background(), h.addr, h.fp, h.token(t), host)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func lineAt(i int, host string) logline.Line {
	return logline.Line{Time: time.Date(2026, 12, 16, 10, 0, 0, i, time.UTC), Container: "web", Stream: logstream.Stdout, Text: fmt.Sprint("line ", i), Host: host}
}

func TestTLSLines(t *testing.T) {
	h := startTLS(t)
	key := h.enrolled(t, "vps-1")
	c, err := DialTLS(context.Background(), h.addr, h.fp, key, func() {})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if err := c.Send(lineAt(i, "someone-else")); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	got := h.col.get()
	if len(got) != 5 {
		t.Fatalf("got %d lines", len(got))
	}
	for i, l := range got {
		if l.Text != fmt.Sprint("line ", i) || l.Host != "vps-1" {
			t.Errorf("line %d = %+v", i, l)
		}
	}
	if s := h.errs.String(); s != "hub: enrolled agent for host \"vps-1\"\n" {
		t.Errorf("hub output = %q", s)
	}
	if strings.Contains(h.errs.String(), key) {
		t.Error("hub output holds the key")
	}
}

func TestTLSRefusesPlaintext(t *testing.T) {
	h := startTLS(t)
	c, err := Dial(context.Background(), h.addr, func() {})
	if err == nil {
		err = c.Send(lineAt(0, "x"))
		if cerr := c.Close(); err == nil {
			err = cerr
		}
	}
	if err == nil {
		t.Error("a plaintext client was not refused")
	}
	if n := len(h.col.get()); n != 0 {
		t.Errorf("%d lines stored", n)
	}
	if h.agents.lookups.Load() != 0 || h.agents.enrolls.Load() != 0 {
		t.Error("the hub looked at a plaintext client's request")
	}
}

func TestTLSWrongCertificate(t *testing.T) {
	h := startTLS(t)
	wrong := strings.Repeat("ab", 32)
	if _, err := DialTLS(context.Background(), h.addr, wrong, "somekey", func() {}); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Errorf("DialTLS err = %v", err)
	}
	if _, err := Enroll(context.Background(), h.addr, wrong, "sometoken", "vps-1"); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Errorf("Enroll err = %v", err)
	}
	if h.agents.lookups.Load() != 0 || h.agents.enrolls.Load() != 0 {
		t.Errorf("the hub saw %d key lookups and %d enrolments", h.agents.lookups.Load(), h.agents.enrolls.Load())
	}
}

func TestTLSNoKey(t *testing.T) {
	h := startTLS(t)
	conn, err := grpc.NewClient(h.addr, grpc.WithTransportCredentials(credsFor(h.fp)))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := logsv1.NewHubClient(conn).Push(ctx)
	if err == nil {
		_, err = s.Header()
		if err == nil {
			_, err = s.CloseAndRecv()
		}
	}
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("err = %v", err)
	}
	if n := len(h.col.get()); n != 0 {
		t.Errorf("%d lines stored", n)
	}
}

func TestUnknownKeySameAnswer(t *testing.T) {
	h := startTLS(t)
	h.enrolled(t, "vps-1")
	var msgs, logs []string
	for _, key := range []string{"", "not-the-key", strings.Repeat("A", 43)} {
		before := h.errs.String()
		_, err := DialTLS(context.Background(), h.addr, h.fp, key, func() {})
		if err == nil {
			t.Fatalf("key %q accepted", key)
		}
		msgs = append(msgs, err.Error())
		line := strings.TrimPrefix(h.errs.String(), before)
		if strings.Count(line, "\n") != 1 || !strings.HasPrefix(line, "hub: refused agent at ") {
			t.Errorf("hub output for %q = %q", key, line)
		}
		logs = append(logs, line[strings.Index(line, ": agent")+2:])
	}
	for i := 1; i < len(msgs); i++ {
		if msgs[i] != msgs[0] || logs[i] != logs[0] {
			t.Errorf("answers differ: %q / %q and %q / %q", msgs[0], logs[0], msgs[i], logs[i])
		}
	}
	if !strings.Contains(msgs[0], "refused this agent") || !strings.Contains(msgs[0], "agent key not recognised") {
		t.Errorf("message = %q", msgs[0])
	}
}

func TestTLSRevoked(t *testing.T) {
	h := startTLS(t)
	key := h.enrolled(t, "vps-1")
	if err := h.agents.st.RevokeAgent(context.Background(), "vps-1", time.Now()); err != nil {
		t.Fatal(err)
	}
	_, err := DialTLS(context.Background(), h.addr, h.fp, key, func() {})
	if err == nil || !strings.Contains(err.Error(), "agent revoked") {
		t.Errorf("err = %v", err)
	}
}

func TestEnrollRefusals(t *testing.T) {
	h := startTLS(t)
	ctx := context.Background()
	secret := h.token(t)
	if _, err := Enroll(ctx, h.addr, h.fp, secret, "vps-1"); err != nil {
		t.Fatal(err)
	}
	if _, err := Enroll(ctx, h.addr, h.fp, secret, "vps-2"); err == nil || !strings.Contains(err.Error(), "already used") {
		t.Errorf("used token: %v", err)
	}
	if _, err := Enroll(ctx, h.addr, h.fp, "unknown", "vps-2"); err == nil || !strings.Contains(err.Error(), "not recognised") {
		t.Errorf("unknown token: %v", err)
	}
	if _, err := Enroll(ctx, h.addr, h.fp, h.token(t), "vps-1"); err == nil || !strings.Contains(err.Error(), "already has an enrolled agent") {
		t.Errorf("taken host: %v", err)
	}
	if _, err := Enroll(ctx, h.addr, h.fp, h.token(t), ""); err == nil {
		t.Error("empty host accepted")
	}
	for _, s := range []string{"unknown", secret} {
		if strings.Contains(h.errs.String(), s) {
			t.Errorf("hub output holds %q", s)
		}
	}
	if n := strings.Count(h.errs.String(), "\n"); n != 5 {
		t.Errorf("hub wrote %d lines: %q", n, h.errs.String())
	}
}

func TestEnrollNeedsTLS(t *testing.T) {
	addr, _ := startServer(t, &collector{})
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	reply, err := logsv1.NewHubClient(conn).Enroll(ctx, &logsv1.EnrollRequest{TokenSecret: "x", Host: "h"})
	if err == nil || reply.GetAgentKey() != "" {
		t.Errorf("reply = %v, err = %v", reply, err)
	}
}

func credsFor(fp string) credentials.TransportCredentials {
	return credentials.NewTLS(enroll.PinnedConfig(fp))
}
