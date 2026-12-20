package hub

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"reflect"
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
			ContainerID: strings.Repeat("ab", 32), Image: "myapp:1.4", ComposeProject: "shop", ComposeService: "web", Occurrence: 3},
		"empty": {Time: ts, Container: "web", Stream: logstream.Stderr, Text: "x"},
	} {
		got, err := FromProto(ToProto(l))
		if err != nil {
			t.Fatal(err)
		}
		if got.Host != l.Host || got.ContainerID != l.ContainerID || got.Image != l.Image ||
			got.ComposeProject != l.ComposeProject || got.ComposeService != l.ComposeService || got.Occurrence != l.Occurrence {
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
	if got.Host != "" || got.ContainerID != "" || got.Image != "" || got.ComposeProject != "" || got.ComposeService != "" || got.Occurrence != 0 {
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
		"compose_service": {9, protoreflect.StringKind}, "occurrence": {10, protoreflect.Uint32Kind},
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
	c := Dial(context.Background(), addr, &safeBuf{})
	for i := 0; i < 1000; i++ {
		l := logline.Line{Time: time.Unix(1000, int64(i)), Container: "web", Stream: logstream.Stdout, Text: fmt.Sprint(i)}
		if err := c.Send(l); err != nil {
			t.Fatal(err)
		}
	}
	drain(t, c)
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
	c := Dial(context.Background(), addr, &safeBuf{})
	defer c.Close()
	c.Send(lineAt(0, ""))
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
			c := Dial(context.Background(), addr, &safeBuf{})
			for i := 0; i < 200; i++ {
				c.Send(logline.Line{Time: time.Unix(1, 0), Container: fmt.Sprint("c", a), Stream: logstream.Stdout, Text: strings.Repeat("z", 100)})
			}
			drain(t, c)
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

// drain waits until the client's lines are all confirmed.
func drain(t *testing.T, c *Client) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.Drain(ctx); err != nil {
		t.Fatalf("Drain: %v", err)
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
	c := DialTLS(context.Background(), h.addr, h.fp, key, &safeBuf{}, func() {})
	for i := 0; i < 5; i++ {
		if err := c.Send(lineAt(i, "someone-else")); err != nil {
			t.Fatal(err)
		}
	}
	drain(t, c)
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
	var msgs safeBuf
	c := Dial(context.Background(), h.addr, &msgs)
	c.Send(lineAt(0, "x"))
	waitFor(t, func() bool { return strings.Contains(msgs.String(), "lost connection") }, "the plaintext client to give up its first try")
	c.Close()
	if n := len(h.col.get()); n != 0 {
		t.Errorf("%d lines stored", n)
	}
	if h.agents.lookups.Load() != 0 || h.agents.enrolls.Load() != 0 {
		t.Error("the hub looked at a plaintext client's request")
	}
}

// refusal is what a client told its agent was refused: onRefused ran once, and
// then Err returns the reason.
type refusal struct {
	calls atomic.Int32
	done  chan struct{}
}

func newRefusal() *refusal { return &refusal{done: make(chan struct{})} }

func (r *refusal) fn() {
	if r.calls.Add(1) == 1 {
		close(r.done)
	}
}

// waitRefused waits for the refusal and returns the client's error for it.
func (r *refusal) waitRefused(t *testing.T, c *Client) error {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the client was never refused")
	}
	waitFor(t, func() bool { return c.Err() != nil }, "Err to return the reason")
	return c.Err()
}

func waitFor(t *testing.T, cond func() bool, what string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestTLSWrongCertificate(t *testing.T) {
	h := startTLS(t)
	wrong := strings.Repeat("ab", 32)
	r := newRefusal()
	c := DialTLS(context.Background(), h.addr, wrong, "somekey", &safeBuf{}, r.fn)
	defer c.Close()
	if err := r.waitRefused(t, c); !strings.Contains(err.Error(), "does not match") {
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
		t.Errorf("Push err = %v", err)
	}
	// Deliver is a second way in: it must refuse a missing key just the same.
	d, err := logsv1.NewHubClient(conn).Deliver(ctx)
	if err == nil {
		d.Send(protoLine(1))
		_, err = d.Recv()
	}
	if status.Code(err) != codes.Unauthenticated {
		t.Errorf("Deliver err = %v", err)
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
		r := newRefusal()
		c := DialTLS(context.Background(), h.addr, h.fp, key, &safeBuf{}, r.fn)
		err := r.waitRefused(t, c)
		c.Close()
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
	r := newRefusal()
	c := DialTLS(context.Background(), h.addr, h.fp, key, &safeBuf{}, r.fn)
	defer c.Close()
	if err := r.waitRefused(t, c); !strings.Contains(err.Error(), "agent revoked") {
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

// ---- Deliver on the server (ADR 0035) ----

// fakeDeliver is a server stream that returns its lines and then io.EOF.
// Every Send goes through onSend; the ones that return nil are recorded.
type fakeDeliver struct {
	grpc.ServerStream
	ctx    context.Context
	lines  []*logsv1.Line
	next   int
	onSend func(n uint64) error

	mu   sync.Mutex
	acks []uint64
}

func (f *fakeDeliver) Context() context.Context { return f.ctx }

func (f *fakeDeliver) Recv() (*logsv1.Line, error) {
	if f.next >= len(f.lines) {
		return nil, io.EOF
	}
	f.next++
	return f.lines[f.next-1], nil
}

func (f *fakeDeliver) Send(a *logsv1.Ack) error {
	if f.onSend != nil {
		if err := f.onSend(a.Lines); err != nil {
			return err
		}
	}
	f.mu.Lock()
	f.acks = append(f.acks, a.Lines)
	f.mu.Unlock()
	return nil
}

func (f *fakeDeliver) recorded() []uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]uint64(nil), f.acks...)
}

func protoLine(i int) *logsv1.Line {
	return ToProto(logline.Line{Time: time.Unix(1000, int64(i)), Container: "web", Stream: logstream.Stdout, Text: fmt.Sprint("l", i)})
}

// funcSink adapts a function to a logline.Sink.
type funcSink func(logline.Line) error

func (f funcSink) Send(l logline.Line) error { return f(l) }

// TestDeliverFinalAckBeforeError forces the one order in which only the
// handler's final ack can tell the agent that three lines were stored: the ack
// goroutine is stuck sending count 1 while lines 2, 3 and the refused line 4
// are handled, and its send then fails, so it never sends 3 itself.
func TestDeliverFinalAckBeforeError(t *testing.T) {
	entered := make(chan struct{}) // closed when the first ack with count >= 1 is being sent
	refused := make(chan struct{}) // closed when line 4 reaches the sink
	var once, onceRefused sync.Once
	fake := &fakeDeliver{ctx: context.Background()}
	for i := 1; i <= 4; i++ {
		fake.lines = append(fake.lines, protoLine(i))
	}
	failed := false
	fake.onSend = func(n uint64) error {
		if n >= 1 && !failed {
			failed = true
			once.Do(func() { close(entered) })
			<-refused
			return errors.New("link lost")
		}
		return nil
	}
	sink := funcSink(func(l logline.Line) error {
		switch l.Text {
		case "l2":
			<-entered
		case "l4":
			onceRefused.Do(func() { close(refused) })
			return fmt.Errorf("store: bad time: %w", logline.ErrRefused)
		}
		return nil
	})
	s := &Server{sink: sink, errOut: &safeBuf{}}
	err := s.Deliver(fake)
	if status.Code(err) != codes.InvalidArgument {
		t.Fatalf("err = %v, want InvalidArgument", err)
	}
	if got, want := fake.recorded(), []uint64{0, 3}; !reflect.DeepEqual(got, want) {
		t.Errorf("acks = %v, want %v", got, want)
	}
}

func TestDeliverAcksAfterStore(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{})
	var once sync.Once
	sink := funcSink(func(l logline.Line) error {
		if l.Text == "l2" {
			once.Do(func() { close(entered) })
			<-release
		}
		return nil
	})
	fake := &fakeDeliver{ctx: context.Background(), lines: []*logsv1.Line{protoLine(1), protoLine(2)}}
	s := &Server{sink: sink, errOut: &safeBuf{}}
	done := make(chan error, 1)
	go func() { done <- s.Deliver(fake) }()
	<-entered
	// Line 2 is in the sink: no ack may count it. Wait until line 1's ack is out.
	deadline := time.Now().Add(2 * time.Second)
	for len(fake.recorded()) < 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := fake.recorded(); !reflect.DeepEqual(got, []uint64{0, 1}) {
		t.Errorf("acks while the sink is blocked = %v, want [0 1]", got)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := fake.recorded(); got[len(got)-1] != 2 {
		t.Errorf("acks at the end = %v, want last 2", got)
	}
}

func TestPushOldAgent(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	addr, _ := startServer(t, st)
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
	p := protoLine(1) // no occurrence: an older agent
	for i := 0; i < 2; i++ {
		if err := s.Send(p); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.CloseAndRecv(); err != nil {
		t.Fatal(err)
	}
	got, err := st.Last(ctx, "", "web", time.Time{}, 10)
	if err != nil || len(got) != 2 {
		t.Errorf("stored %d lines, %v; want 2", len(got), err)
	}
}

func TestPushOldAgentTLS(t *testing.T) {
	h := startTLS(t)
	key := h.enrolled(t, "vps-1")
	conn, err := grpc.NewClient(h.addr, grpc.WithTransportCredentials(credsFor(h.fp)), grpc.WithPerRPCCredentials(keyCreds{key}))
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
	if md, err := s.Header(); err != nil || md == nil {
		t.Fatalf("header = %v, %v", md, err)
	}
	p := protoLine(1)
	p.Host = "someone-else"
	if err := s.Send(p); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CloseAndRecv(); err != nil {
		t.Fatal(err)
	}
	got := h.col.get()
	if len(got) != 1 || got[0].Host != "vps-1" {
		t.Errorf("stored %+v, want one line with host vps-1", got)
	}
}

// ---- The agent's client (ADR 0035) ----

// scriptHub is a hub whose Deliver is a function, to cut streams on purpose.
type scriptHub struct {
	logsv1.UnimplementedHubServer
	deliver func(logsv1.Hub_DeliverServer) error
}

func (h *scriptHub) Deliver(s logsv1.Hub_DeliverServer) error { return h.deliver(s) }

func startScript(t *testing.T, fn func(logsv1.Hub_DeliverServer) error) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	logsv1.RegisterHubServer(srv, &scriptHub{deliver: fn})
	go srv.Serve(lis)
	t.Cleanup(srv.Stop)
	return lis.Addr().String()
}

// serveAt serves a hub on a fixed address, as a restarted hub would.
func serveAt(t *testing.T, addr string, sink logline.Sink) func() {
	t.Helper()
	var lis net.Listener
	var err error
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if lis, err = net.Listen("tcp", addr); err == nil {
			break
		}
	}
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
			<-done
		})
	}
	t.Cleanup(stop)
	return stop
}

func fastWait(counter *atomic.Int32) func(int) time.Duration {
	return func(int) time.Duration {
		counter.Add(1)
		return time.Millisecond
	}
}

func TestRetryWait(t *testing.T) {
	want := []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second,
		4 * time.Second, 8 * time.Second, 15 * time.Second, 15 * time.Second, 15 * time.Second}
	for n, w := range want {
		if got := retryWait(n); got != w {
			t.Errorf("retryWait(%d) = %v, want %v", n, got, w)
		}
	}
	if got := retryWait(1000); got != 15*time.Second {
		t.Errorf("retryWait(1000) = %v", got)
	}
}

func TestClientMessages(t *testing.T) {
	t.Run("hub away", func(t *testing.T) {
		addr := closedAddr(t)
		var tries atomic.Int32
		var msgs safeBuf
		c := newClient(context.Background(), addr, &msgs, options{wait: fastWait(&tries)})
		defer c.Close()
		for i := 0; i < 50; i++ {
			c.Send(lineAt(i, ""))
		}
		waitFor(t, func() bool { return tries.Load() >= 4 }, "four failed tries")
		var col collector
		serveAt(t, addr, &col)
		drain(t, c)
		if got := len(col.get()); got != 50 {
			t.Errorf("stored %d lines, want 50", got)
		}
		// The last line is confirmed just before "is back" is written, so drain
		// can return first. Close waits for the goroutine that writes it.
		c.Close()
		lines := strings.Split(strings.TrimSuffix(msgs.String(), "\n"), "\n")
		if len(lines) != 2 || !strings.Contains(lines[0], "lost connection to hub at "+addr) || !strings.Contains(lines[1], "is back") {
			t.Errorf("messages = %q, want one lost and one back", msgs.String())
		}
	})
	t.Run("sink fails", func(t *testing.T) {
		var tries atomic.Int32
		addr, _ := startServer(t, funcSink(func(logline.Line) error { return errors.New("disk full") }))
		var msgs safeBuf
		c := newClient(context.Background(), addr, &msgs, options{wait: fastWait(&tries)})
		for i := 0; i < 20; i++ {
			c.Send(lineAt(i, ""))
		}
		waitFor(t, func() bool { return tries.Load() >= 4 }, "four failed tries")
		c.Close()
		if n := strings.Count(msgs.String(), "\n"); n != 1 || !strings.Contains(msgs.String(), "lost connection") {
			t.Errorf("messages = %q, want one lost", msgs.String())
		}
	})
}

func TestClientLimit(t *testing.T) {
	addr := closedAddr(t) // nothing is ever confirmed
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var tries atomic.Int32
	const limit = 2000
	c := newClient(ctx, addr, &safeBuf{}, options{limit: limit, wait: fastWait(&tries)})
	defer c.Close()
	small := func(i int) logline.Line { l := lineAt(i, ""); l.Text = strings.Repeat("a", 100); return l }
	for i := 0; i < 3; i++ { // 3 x 612 bytes fit under 2000
		if err := c.Send(small(i)); err != nil {
			t.Fatal(err)
		}
	}
	res := make(chan error, 1)
	go func() { res <- c.Send(small(3)) }()
	select {
	case err := <-res:
		t.Fatalf("Send returned %v at the limit", err)
	case <-time.After(150 * time.Millisecond):
	}
	if k := c.kept(); k > limit {
		t.Errorf("kept %d bytes, limit %d", k, limit)
	}
	cancel()
	select {
	case err := <-res:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("Send = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancel did not unblock Send")
	}
	if k := c.kept(); k > limit {
		t.Errorf("kept %d bytes, limit %d", k, limit)
	}

	// A single line over the limit is accepted when nothing else is kept.
	c2 := newClient(context.Background(), addr, &safeBuf{}, options{limit: 1000, wait: fastWait(&tries)})
	defer c2.Close()
	big := lineAt(0, "")
	big.Text = strings.Repeat("b", 5000)
	if err := c2.Send(big); err != nil {
		t.Errorf("oversized single line: %v", err)
	}
}

func TestClientResendsUnacked(t *testing.T) {
	var mu sync.Mutex
	var got []string
	var conns int
	addr := startScript(t, func(s logsv1.Hub_DeliverServer) error {
		mu.Lock()
		conns++
		n := conns
		mu.Unlock()
		if err := s.Send(&logsv1.Ack{}); err != nil {
			return err
		}
		for count := uint64(1); ; count++ {
			p, err := s.Recv()
			if err != nil {
				return err
			}
			mu.Lock()
			got = append(got, string(p.GetText()))
			mu.Unlock()
			if n == 1 && count == 3 {
				return status.Error(codes.Unavailable, "cut before the ack") // stored, never acknowledged
			}
			if n > 1 {
				if err := s.Send(&logsv1.Ack{Lines: count}); err != nil {
					return err
				}
			}
		}
	})
	var tries atomic.Int32
	c := newClient(context.Background(), addr, &safeBuf{}, options{wait: fastWait(&tries)})
	defer c.Close()
	for i := 0; i < 3; i++ {
		c.Send(lineAt(i, ""))
	}
	drain(t, c)
	mu.Lock()
	defer mu.Unlock()
	want := []string{"line 0", "line 1", "line 2", "line 0", "line 1", "line 2"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("hub received %q, want %q", got, want)
	}
}

func TestClientRefusedLine(t *testing.T) {
	var col collector
	refuse := funcSink(func(l logline.Line) error {
		if strings.Contains(l.Text, "secret-bad") {
			return fmt.Errorf("store: unknown stream: %w", logline.ErrRefused)
		}
		return col.Send(l)
	})
	addr, _ := startServer(t, refuse)
	var msgs safeBuf
	c := Dial(context.Background(), addr, &msgs)
	defer c.Close()
	line := func(text string) logline.Line {
		l := lineAt(0, "")
		l.Text = text
		return l
	}
	for _, text := range []string{"good1", strings.Repeat("secret-huge", 400000), "good2", "secret-bad", "good3"} {
		if err := c.Send(line(text)); err != nil {
			t.Fatal(err)
		}
	}
	drain(t, c)
	var texts []string
	for _, l := range col.get() {
		texts = append(texts, l.Text)
	}
	if want := []string{"good1", "good2", "good3"}; !reflect.DeepEqual(texts, want) {
		t.Errorf("stored %q, want %q", texts, want)
	}
	out := msgs.String()
	if n := strings.Count(out, "\n"); n != 2 {
		t.Errorf("messages = %q, want one per dropped line", out)
	}
	if strings.Contains(out, "secret") || !strings.Contains(out, `"web"`) {
		t.Errorf("messages = %q: want the container and no text", out)
	}
}

func TestClientRefusedAgent(t *testing.T) {
	h := startTLS(t)
	good := h.enrolled(t, "vps-1")
	revoked := h.enrolled(t, "vps-2")
	if err := h.agents.st.RevokeAgent(context.Background(), "vps-2", time.Now()); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, fp, key, want string
	}{
		{"unknown key", h.fp, "not-a-key", "refused this agent"},
		{"revoked agent", h.fp, revoked, "agent revoked"},
		{"wrong certificate", strings.Repeat("cd", 32), good, "does not match"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := h.agents.lookups.Load()
			var msgs safeBuf
			r := newRefusal()
			c := DialTLS(context.Background(), h.addr, tc.fp, tc.key, &msgs, r.fn)
			defer c.Close()
			c.Send(lineAt(0, ""))
			err := r.waitRefused(t, c)
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if sendErr := c.Send(lineAt(1, "")); sendErr == nil || sendErr.Error() != err.Error() {
				t.Errorf("Send after refusal = %v", sendErr)
			}
			if dErr := c.Drain(context.Background()); dErr == nil || dErr.Error() != err.Error() {
				t.Errorf("Drain after refusal = %v", dErr)
			}
			time.Sleep(700 * time.Millisecond) // longer than the first wait of 250 ms
			if n := r.calls.Load(); n != 1 {
				t.Errorf("onRefused ran %d times", n)
			}
			if tc.name != "wrong certificate" {
				if n := h.agents.lookups.Load() - before; n != 1 {
					t.Errorf("the hub checked the key %d times, want 1 (no second try)", n)
				}
			}
			if strings.Contains(msgs.String(), "lost connection") {
				t.Errorf("a refusal wrote a lost message: %q", msgs.String())
			}
			if strings.Contains(msgs.String(), tc.key) {
				t.Errorf("messages hold the key: %q", msgs.String())
			}
		})
	}

	t.Run("a Send at the limit waits for onRefused", func(t *testing.T) {
		called := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		onRefused := func() {
			once.Do(func() { close(called) })
			<-release
		}
		c := newClient(context.Background(), h.addr, &safeBuf{}, options{
			fingerprint: h.fp, key: "not-a-key", onRefused: onRefused, limit: 600})
		defer c.Close()
		if err := c.Send(lineAt(0, "")); err != nil { // 513 bytes: kept
			t.Fatal(err)
		}
		res := make(chan error, 1)
		go func() { res <- c.Send(lineAt(1, "")) }() // does not fit: waits
		select {
		case <-called:
		case <-time.After(10 * time.Second):
			t.Fatal("onRefused never ran")
		}
		select {
		case err := <-res:
			t.Fatalf("Send returned %v while onRefused was still running", err)
		case <-time.After(200 * time.Millisecond):
		}
		close(release)
		select {
		case err := <-res:
			if err == nil || !strings.Contains(err.Error(), "refused") {
				t.Errorf("Send = %v, want the refusal", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("Send never returned after onRefused did")
		}
	})
}

func TestClientCloseOnCancel(t *testing.T) {
	addr, _ := startServer(t, blockSink{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := newClient(ctx, addr, &safeBuf{}, options{limit: 1000})
	if err := c.Send(lineAt(0, "")); err != nil {
		t.Fatal(err)
	}
	res := make(chan error, 1)
	go func() { res <- c.Send(lineAt(1, "")) }() // blocked at the limit
	select {
	case err := <-res:
		t.Fatalf("Send returned %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	select {
	case <-res:
	case <-time.After(2 * time.Second):
		t.Fatal("Send still blocked after cancel")
	}
	closed := make(chan struct{})
	go func() { c.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close took over 2s")
	}
}

// ---- Resume (ADR 0046) ----

var resumeT = time.Date(2026, 12, 18, 9, 30, 0, 123456789, time.UTC)

// storedLine is a line of container "web" with the given host, ID and time.
func storedLine(host, id string, ts time.Time, text string) logline.Line {
	return logline.Line{Time: ts, Container: "web", Stream: logstream.Stdout, Text: text, Host: host, ContainerID: id}
}

func openStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

// startTLSSink is startTLS with the sink the test picks. mk gets the hub's
// store, which also holds the agents.
func startTLSSink(t *testing.T, mk func(st *store.Store) logline.Sink) *tlsHub {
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
	h := &tlsHub{fp: fp, addr: lis.Addr().String(), agents: &countingAgents{st: st}, errs: &safeBuf{}}
	sink := mk(st)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ServeTLS(ctx, lis, cert, h.agents, sink, h.errs) }()
	t.Cleanup(func() {
		cancel()
		<-done
		st.Close()
	})
	return h
}

func resumeCall(ctx context.Context, conn *grpc.ClientConn, host, id string) (*logsv1.ResumeReply, error) {
	return logsv1.NewHubClient(conn).Resume(ctx, &logsv1.ResumeRequest{Container: "web", ContainerId: id, Host: host})
}

func TestResumeAnswers(t *testing.T) {
	st := openStore(t)
	if err := st.Append(
		storedLine("h", "old", resumeT.Add(-time.Hour), "a"),
		storedLine("h", "old", resumeT.Add(-time.Minute), "b"),
		storedLine("h", "new", resumeT, "c"),
		storedLine("other", "old", resumeT.Add(time.Hour), "d"),
	); err != nil {
		t.Fatal(err)
	}
	addr, _ := startServer(t, st)
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, tc := range []struct {
		name, host, id string
		want           *time.Time
	}{
		{"known ID", "h", "new", &resumeT},
		{"unknown ID", "h", "nope", nil},
		{"same name, newer line has another ID", "h", "old", nil},
		{"empty ID", "h", "", nil},
		{"the request's host decides", "other", "old", ptr(resumeT.Add(time.Hour))},
		{"a host with no lines", "third", "new", nil},
	} {
		reply, err := resumeCall(ctx, conn, tc.host, tc.id)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if tc.want == nil {
			if reply.GetTime() != nil {
				t.Errorf("%s: time = %v, want none", tc.name, reply.GetTime().AsTime())
			}
		} else if reply.GetTime() == nil || !reply.GetTime().AsTime().Equal(*tc.want) {
			t.Errorf("%s: time = %v, want %v", tc.name, reply.GetTime(), tc.want)
		}
	}
}

func ptr[T any](v T) *T { return &v }

func TestResumeTLSUsesEnrolledHost(t *testing.T) {
	h := startTLSSink(t, func(st *store.Store) logline.Sink { return st })
	key := h.enrolled(t, "vps-1")
	if err := h.agents.st.Append(
		storedLine("vps-1", "id1", resumeT, "a"),
		storedLine("other", "id1", resumeT.Add(time.Hour), "b"),
	); err != nil {
		t.Fatal(err)
	}
	conn, err := grpc.NewClient(h.addr, grpc.WithTransportCredentials(credsFor(h.fp)), grpc.WithPerRPCCredentials(keyCreds{key}))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, host := range []string{"other", "", "vps-1", "nobody"} {
		reply, err := resumeCall(ctx, conn, host, "id1")
		if err != nil {
			t.Fatalf("host %q: %v", host, err)
		}
		if reply.GetTime() == nil || !reply.GetTime().AsTime().Equal(resumeT) {
			t.Errorf("request host %q: time = %v, want %v from the enrolled host", host, reply.GetTime(), resumeT)
		}
	}
	if h.errs.String() != "hub: enrolled agent for host \"vps-1\"\n" {
		t.Errorf("hub output = %q", h.errs.String())
	}
}

func TestResumeTLSNoKey(t *testing.T) {
	h := startTLSSink(t, func(st *store.Store) logline.Sink { return st })
	h.enrolled(t, "vps-1")
	for name, opts := range map[string][]grpc.DialOption{
		"no key":    {grpc.WithTransportCredentials(credsFor(h.fp))},
		"wrong key": {grpc.WithTransportCredentials(credsFor(h.fp)), grpc.WithPerRPCCredentials(keyCreds{"not-the-key"})},
	} {
		before := h.errs.String()
		conn, err := grpc.NewClient(h.addr, opts...)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		reply, err := resumeCall(ctx, conn, "vps-1", "id1")
		cancel()
		conn.Close()
		if status.Code(err) != codes.Unauthenticated || reply != nil {
			t.Errorf("%s: reply %v, err %v", name, reply, err)
		}
		line := strings.TrimPrefix(h.errs.String(), before)
		if strings.Count(line, "\n") != 1 || !strings.HasPrefix(line, "hub: refused agent at ") {
			t.Errorf("%s: hub output = %q", name, line)
		}
	}
}

func TestResumeNoPositions(t *testing.T) {
	addr, _ := startServer(t, &collector{})
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := resumeCall(ctx, conn, "h", "id1"); status.Code(err) != codes.Unimplemented {
		t.Errorf("err = %v, want Unimplemented", err)
	}
}

// resumeHub is a hub whose Deliver and Resume are functions.
type resumeHub struct {
	logsv1.UnimplementedHubServer
	deliver func(logsv1.Hub_DeliverServer) error
	resume  func(context.Context, *logsv1.ResumeRequest) (*logsv1.ResumeReply, error)
}

func (h *resumeHub) Deliver(s logsv1.Hub_DeliverServer) error { return h.deliver(s) }
func (h *resumeHub) Resume(ctx context.Context, r *logsv1.ResumeRequest) (*logsv1.ResumeReply, error) {
	return h.resume(ctx, r)
}

// holdDeliver accepts the stream and holds it open until the hub stops.
func holdDeliver(s logsv1.Hub_DeliverServer) error {
	if err := s.Send(&logsv1.Ack{Lines: 0}); err != nil {
		return err
	}
	<-s.Context().Done()
	return s.Context().Err()
}

// startHubAt serves impl on addr, as a restarted hub would, and returns a
// function that stops it at once.
func startHubAt(t *testing.T, addr string, impl logsv1.HubServer) func() {
	t.Helper()
	var lis net.Listener
	var err error
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if lis, err = net.Listen("tcp", addr); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer()
	logsv1.RegisterHubServer(srv, impl)
	go srv.Serve(lis)
	var once sync.Once
	stop := func() { once.Do(srv.Stop) }
	t.Cleanup(stop)
	return stop
}

func answers(ts time.Time) *resumeHub {
	return &resumeHub{deliver: holdDeliver, resume: func(context.Context, *logsv1.ResumeRequest) (*logsv1.ResumeReply, error) {
		return &logsv1.ResumeReply{Time: timestamppb.New(ts)}, nil
	}}
}

func resumeAsync(c *Client, ctx context.Context) <-chan resumeResult {
	ch := make(chan resumeResult, 1)
	go func() {
		got, err := c.Resume(ctx, "h", "web", "id1")
		ch <- resumeResult{got, err}
	}()
	return ch
}

type resumeResult struct {
	t   time.Time
	err error
}

func TestClientResumeWaitsForHub(t *testing.T) {
	addr := closedAddr(t)
	var tries atomic.Int32
	var msgs safeBuf
	c := newClient(context.Background(), addr, &msgs, options{wait: fastWait(&tries)})
	defer c.Close()
	res := resumeAsync(c, context.Background())
	waitFor(t, func() bool { return tries.Load() >= 3 }, "three failed tries")
	select {
	case r := <-res:
		t.Fatalf("Resume returned %v, %v while the hub was away", r.t, r.err)
	case <-time.After(300 * time.Millisecond):
	}
	startHubAt(t, addr, answers(resumeT))
	select {
	case r := <-res:
		if r.err != nil || !r.t.Equal(resumeT) {
			t.Errorf("Resume = %v, %v; want %v", r.t, r.err, resumeT)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Resume never returned after the hub came back")
	}
	if strings.Contains(msgs.String(), "where to resume") {
		t.Errorf("messages = %q", msgs.String())
	}
}

func TestClientResumeRetriesOnDrop(t *testing.T) {
	addr := closedAddr(t)
	entered := make(chan struct{}, 10)
	failDeliver := make(chan struct{})
	var delivers atomic.Int32
	first := &resumeHub{
		deliver: func(s logsv1.Hub_DeliverServer) error {
			if err := s.Send(&logsv1.Ack{Lines: 0}); err != nil {
				return err
			}
			if delivers.Add(1) == 1 {
				// The first connection's stream ends with an error while the
				// Resume call is still open: the client drops that connection
				// under the call, which then ends as Canceled.
				select {
				case <-failDeliver:
					return status.Error(codes.Unavailable, "cut")
				case <-s.Context().Done():
					return nil
				}
			}
			<-s.Context().Done()
			return nil
		},
		resume: func(ctx context.Context, _ *logsv1.ResumeRequest) (*logsv1.ResumeReply, error) {
			entered <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	stopFirst := startHubAt(t, addr, first)
	var tries atomic.Int32
	var msgs safeBuf
	c := newClient(context.Background(), addr, &msgs, options{wait: fastWait(&tries)})
	defer c.Close()
	res := resumeAsync(c, context.Background())
	waitEntered := func(what string) {
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatalf("Resume never reached the hub (%s)", what)
		}
	}
	waitEntered("first connection")
	close(failDeliver) // the first connection is dropped under the open call
	select {
	case <-entered: // the call is asked again on the next connection
	case r := <-res:
		t.Fatalf("Resume returned %v, %v when its connection dropped", r.t, r.err)
	case <-time.After(10 * time.Second):
		t.Fatal("Resume was never asked again")
	}
	stopFirst() // the hub restarts: the second call is cut too
	startHubAt(t, addr, answers(resumeT))
	select {
	case r := <-res:
		if r.err != nil || !r.t.Equal(resumeT) {
			t.Errorf("Resume = %v, %v; want %v", r.t, r.err, resumeT)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Resume never returned")
	}
	if strings.Contains(msgs.String(), "where to resume") {
		t.Errorf("fallback message written: %q", msgs.String())
	}
}

func TestClientResumeFallback(t *testing.T) {
	for _, code := range []codes.Code{codes.Unimplemented, codes.Internal, codes.InvalidArgument} {
		t.Run(code.String(), func(t *testing.T) {
			impl := &resumeHub{deliver: holdDeliver, resume: func(context.Context, *logsv1.ResumeRequest) (*logsv1.ResumeReply, error) {
				return nil, status.Error(code, "secret detail the hub wrote")
			}}
			addr := closedAddr(t)
			startHubAt(t, addr, impl)
			var msgs safeBuf
			c := Dial(context.Background(), addr, &msgs)
			defer c.Close()
			for i := 0; i < 3; i++ {
				got, err := c.Resume(context.Background(), "h", "web", "id1")
				if err != nil || !got.IsZero() {
					t.Errorf("call %d = %v, %v; want the zero time", i, got, err)
				}
			}
			want := "agent: hub at " + addr + " cannot say where to resume (" + code.String() + "); reading containers from the start\n"
			if msgs.String() != want {
				t.Errorf("messages = %q, want %q", msgs.String(), want)
			}
		})
	}
}

func TestClientResumeCancel(t *testing.T) {
	c := Dial(context.Background(), closedAddr(t), &safeBuf{})
	defer c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	res := resumeAsync(c, ctx)
	select {
	case r := <-res:
		t.Fatalf("Resume returned %v, %v before the cancel", r.t, r.err)
	case <-time.After(100 * time.Millisecond):
	}
	cancel()
	select {
	case r := <-res:
		if !errors.Is(r.err, context.Canceled) || !r.t.IsZero() {
			t.Errorf("Resume = %v, %v", r.t, r.err)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("Resume did not return within 100 ms of the cancel")
	}
}

func TestClientResumeRefused(t *testing.T) {
	h := startTLSSink(t, func(st *store.Store) logline.Sink { return st })
	var msgs safeBuf
	r := newRefusal()
	c := DialTLS(context.Background(), h.addr, h.fp, "not-a-key", &msgs, r.fn)
	defer c.Close()
	res := resumeAsync(c, context.Background())
	err := r.waitRefused(t, c)
	select {
	case got := <-res:
		if got.err == nil || got.err.Error() != err.Error() || !got.t.IsZero() {
			t.Errorf("Resume = %v, %v; want the refusal %v", got.t, got.err, err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Resume never returned after the refusal")
	}
	if r.calls.Load() != 1 {
		t.Errorf("onRefused ran %d times", r.calls.Load())
	}
	// A call made after the refusal returns it too.
	if _, err2 := c.Resume(context.Background(), "h", "web", "id1"); err2 == nil || err2.Error() != err.Error() {
		t.Errorf("Resume after the refusal = %v", err2)
	}
	if strings.Contains(msgs.String(), "where to resume") {
		t.Errorf("fallback message written: %q", msgs.String())
	}
}

// failingPositions is a sink whose Latest fails, with a text a leak would show.
type failingPositions struct{ collector }

func (*failingPositions) Latest(context.Context, string, string, string) (time.Time, bool, error) {
	return time.Time{}, false, errors.New("disk on fire")
}

func TestResumeNoSecrets(t *testing.T) {
	check := func(t *testing.T, what string, secrets []string, outs ...string) {
		t.Helper()
		for _, o := range outs {
			for _, s := range secrets {
				if s != "" && strings.Contains(o, s) {
					t.Errorf("%s: output %q holds a secret", what, o)
				}
			}
		}
	}
	t.Run("fallback", func(t *testing.T) {
		h := startTLS(t) // its sink has no Latest
		secret := h.token(t)
		key, err := Enroll(context.Background(), h.addr, h.fp, secret, "vps-1")
		if err != nil {
			t.Fatal(err)
		}
		var msgs safeBuf
		c := DialTLS(context.Background(), h.addr, h.fp, key, &msgs, func() {})
		defer c.Close()
		if got, err := c.Resume(context.Background(), "vps-1", "web", "id1"); err != nil || !got.IsZero() {
			t.Fatalf("Resume = %v, %v", got, err)
		}
		if !strings.Contains(msgs.String(), "cannot say where to resume (Unimplemented)") {
			t.Fatalf("no fallback message: %q", msgs.String())
		}
		check(t, "fallback", []string{key, secret}, msgs.String(), h.errs.String())
	})
	t.Run("hub internal error", func(t *testing.T) {
		h := startTLSSink(t, func(*store.Store) logline.Sink { return &failingPositions{} })
		secret := h.token(t)
		key, err := Enroll(context.Background(), h.addr, h.fp, secret, "vps-1")
		if err != nil {
			t.Fatal(err)
		}
		var msgs safeBuf
		c := DialTLS(context.Background(), h.addr, h.fp, key, &msgs, func() {})
		defer c.Close()
		if got, err := c.Resume(context.Background(), "vps-1", "web", "id1"); err != nil || !got.IsZero() {
			t.Fatalf("Resume = %v, %v", got, err)
		}
		if !strings.Contains(msgs.String(), "(Internal)") || !strings.Contains(h.errs.String(), "hub: resume: ") {
			t.Fatalf("messages = %q, hub = %q", msgs.String(), h.errs.String())
		}
		if strings.Contains(msgs.String(), "disk on fire") {
			t.Errorf("the hub's error text reached the agent: %q", msgs.String())
		}
		check(t, "internal", []string{key, secret}, msgs.String(), h.errs.String())
	})
	t.Run("refusal", func(t *testing.T) {
		h := startTLSSink(t, func(st *store.Store) logline.Sink { return st })
		const badKey = "a-wrong-key-with-a-recognisable-text"
		var msgs safeBuf
		r := newRefusal()
		c := DialTLS(context.Background(), h.addr, h.fp, badKey, &msgs, r.fn)
		defer c.Close()
		_, err := c.Resume(context.Background(), "vps-1", "web", "id1")
		if err == nil {
			t.Fatal("no refusal")
		}
		check(t, "refusal", []string{badKey}, msgs.String(), h.errs.String(), err.Error())
	})
}
