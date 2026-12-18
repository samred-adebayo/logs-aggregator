package hub

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/samred-adebayo/logs-aggregator/internal/enroll"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/proto/logsv1"
)

const (
	// connectTimeout is how long Enroll may take.
	connectTimeout = 5 * time.Second
	// openTimeout is how long one try may take to get the hub's opening ack.
	openTimeout = 5 * time.Second
	// closeGrace is how long Close, and a cancelled context, give the hub to
	// confirm the lines that are still kept.
	closeGrace = 500 * time.Millisecond

	// keptLimit is how many bytes of lines the agent keeps for all
	// containers together (ADR 0035). A line counts as its text length
	// plus lineOverhead.
	keptLimit    = 16 << 20
	lineOverhead = 512

	// maxMsgSize is gRPC's default message limit on the hub. A line whose
	// wire form is larger can never be delivered.
	maxMsgSize = 4 << 20

	minWait = 250 * time.Millisecond
	maxWait = 15 * time.Second

	pingEvery   = 30 * time.Second
	pingTimeout = 10 * time.Second
)

// IsLoopback reports whether addr is "host:port" with a loopback host:
// localhost or a loopback IP address.
func IsLoopback(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" || host == "" {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// retryWait is the wait before try number n+1 after n failed tries in a row:
// 250 ms, doubling, never more than 15 s.
func retryWait(n int) time.Duration {
	d := minWait
	for i := 0; i < n && d < maxWait; i++ {
		d *= 2
	}
	return min(d, maxWait)
}

// keyCreds sends the agent's key with every call. It refuses to do so
// without TLS.
type keyCreds struct{ key string }

func (k keyCreds) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + k.key}, nil
}

func (keyCreds) RequireTransportSecurity() bool { return true }

// explain turns an error from the hub into the sentence the agent prints.
func explain(addr string, err error) error {
	switch status.Code(err) {
	case codes.Unauthenticated, codes.AlreadyExists, codes.InvalidArgument, codes.FailedPrecondition:
		return fmt.Errorf("hub at %s refused this agent: %s", addr, status.Convert(err).Message())
	}
	return fmt.Errorf("cannot reach hub at %s: %w", addr, err)
}

// entry is one kept line: not yet confirmed as stored by the hub.
type entry struct {
	line      *logsv1.Line
	size      int
	container string
}

// options are what Dial and DialTLS differ in, and what tests change.
type options struct {
	fingerprint string // set: TLS to the hub with this certificate
	key         string // the agent's key, sent with every try
	onRefused   func() // called once, before the refusal is reported
	limit       int    // bytes kept; 0 means keptLimit
	wait        func(failed int) time.Duration
}

// Client sends lines to a hub and keeps each one until the hub confirms it
// is stored (ADR 0035). It is a logline.Sink, safe for concurrent use.
//
// One goroutine owns the link. When the link fails it reconnects, waiting
// longer between tries, and sends the unconfirmed lines again in order. It
// writes one message when the hub is lost and one when it is back, however
// many tries and lines come between. It gives up only when trying again
// cannot help: the hub refuses the agent's key, or its certificate is not the
// pinned one.
type Client struct {
	addr      string
	ctx       context.Context // the caller's; ends Send's wait
	errOut    io.Writer
	opt       options
	limit     int
	wait      func(failed int) time.Duration
	onRefused func()

	mu        sync.Mutex
	cond      *sync.Cond
	lines     []entry // unconfirmed, oldest first
	size      int     // bytes counted for lines
	closed    bool
	refused   error // set after onRefused returned; the link has ended
	connected bool  // the opening ack of the current try has arrived
	// conn is the connection of the current try, set with connected, and
	// connGen counts the tries that reached that point. Resume uses them.
	conn    *grpc.ClientConn
	connGen uint64
	// resumeNoted is set once the "cannot say where to resume" message is written.
	resumeNoted bool
	// Position in the current try's stream. connSent lines of it have been
	// handed to the stream and connAcked of them confirmed, so lines[0] is
	// line number connAcked of the stream.
	connSent, connAcked int

	linkCtx    context.Context
	linkCancel context.CancelFunc
	linkDone   chan struct{}
	closeOnce  sync.Once

	// Owned by the link goroutine.
	lost     bool
	failures int
}

// Dial returns a client for the hub at addr over plaintext. It does not wait
// for the connection: the link is made in the background, and lines sent
// before it is up are kept. Messages about the link go to errOut. ctx ends a
// Send that waits for room; after it is done Close still gives the hub a short
// time to confirm what is kept.
func Dial(ctx context.Context, addr string, errOut io.Writer) *Client {
	return newClient(ctx, addr, errOut, options{})
}

// DialTLS is Dial over TLS to the hub whose certificate has the given
// fingerprint, as the agent with the given key. Both are checked again at
// every reconnect. When the hub refuses the key, or its certificate is not the
// pinned one, onRefused is called once and then Send, Drain and Err return the
// reason.
func DialTLS(ctx context.Context, addr, fingerprint, key string, errOut io.Writer, onRefused func()) *Client {
	return newClient(ctx, addr, errOut, options{fingerprint: fingerprint, key: key, onRefused: onRefused})
}

func newClient(ctx context.Context, addr string, errOut io.Writer, o options) *Client {
	c := &Client{addr: addr, ctx: ctx, errOut: errOut, opt: o, limit: o.limit, wait: o.wait, onRefused: o.onRefused,
		linkDone: make(chan struct{})}
	if c.limit == 0 {
		c.limit = keptLimit
	}
	if c.wait == nil {
		c.wait = retryWait
	}
	if c.onRefused == nil {
		c.onRefused = func() {}
	}
	c.cond = sync.NewCond(&c.mu)
	c.linkCtx, c.linkCancel = context.WithCancel(context.Background())
	stop := context.AfterFunc(ctx, c.wake)
	go func() {
		defer stop()
		c.link()
	}()
	go func() {
		// Like Close: a cancelled context gives the hub closeGrace to confirm.
		select {
		case <-ctx.Done():
			t := time.NewTimer(closeGrace)
			defer t.Stop()
			select {
			case <-t.C:
				c.linkCancel()
			case <-c.linkDone:
			}
		case <-c.linkDone:
		}
	}()
	return c
}

// wake wakes every goroutine waiting on the condition.
func (c *Client) wake() {
	c.mu.Lock()
	c.cond.Broadcast()
	c.mu.Unlock()
}

// kept returns the bytes counted for the lines kept now.
func (c *Client) kept() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.size
}

// Err returns the reason the hub refused this agent, or nil. It is set only
// after onRefused has returned.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refused
}

// Send keeps the line until the hub confirms it, and returns nil. When the
// kept lines are at the limit it blocks until there is room or the context
// given to Dial is done, and then returns that context's error. A line larger
// than the limit is accepted when nothing else is kept. A line that can never
// be delivered, because its wire size is over 4 MiB, is dropped with one
// message. After the hub refused the agent, Send returns the reason.
func (c *Client) Send(l logline.Line) error {
	pl := ToProto(l)
	if proto.Size(pl) > maxMsgSize {
		c.say("dropped a line of container %q: it is over %d MiB", l.Container, maxMsgSize>>20)
		return nil
	}
	e := entry{line: pl, size: len(l.Text) + lineOverhead, container: l.Container}
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		if c.refused != nil {
			return c.refused
		}
		if c.closed {
			return errors.New("hub client is closed")
		}
		if err := c.ctx.Err(); err != nil {
			return err
		}
		if len(c.lines) == 0 || c.size+e.size <= c.limit {
			break
		}
		c.cond.Wait()
	}
	c.lines = append(c.lines, e)
	c.size += e.size
	c.cond.Broadcast()
	return nil
}

// Drain waits until every kept line is confirmed, or ctx is done, or the hub
// has refused the agent, whose reason it then returns.
func (c *Client) Drain(ctx context.Context) error {
	stop := context.AfterFunc(ctx, c.wake)
	defer stop()
	c.mu.Lock()
	defer c.mu.Unlock()
	for len(c.lines) > 0 {
		if c.refused != nil {
			return c.refused
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		c.cond.Wait()
	}
	return nil
}

// Resume asks the hub for the time of the newest line it holds of the
// container with this name and ID on host (ADR 0046). The zero time means the
// hub has no answer, and the container is to be read from the start. It waits
// while the hub is away, and a call cut by a lost connection is asked again on
// the next one; that never turns into a zero time. A hub that cannot answer
// (an older hub, a store error) also gives the zero time, with one message per
// client. It returns an error only when ctx is done, the client is closed, or
// the hub refused the agent, whose reason it then returns.
func (c *Client) Resume(ctx context.Context, host, container, containerID string) (time.Time, error) {
	stop := context.AfterFunc(ctx, c.wake)
	defer stop()
	var tried uint64
	for {
		c.mu.Lock()
		var conn *grpc.ClientConn
		var gen uint64
		for {
			if c.refused != nil {
				err := c.refused
				c.mu.Unlock()
				return time.Time{}, err
			}
			if err := ctx.Err(); err != nil {
				c.mu.Unlock()
				return time.Time{}, err
			}
			if c.closed {
				c.mu.Unlock()
				return time.Time{}, errors.New("hub client is closed")
			}
			if err := c.ctx.Err(); err != nil {
				c.mu.Unlock()
				return time.Time{}, err
			}
			if c.conn != nil && c.connGen > tried {
				conn, gen = c.conn, c.connGen
				break
			}
			select {
			case <-c.linkDone:
				c.mu.Unlock()
				return time.Time{}, errors.New("hub client is closed")
			default:
			}
			c.cond.Wait()
		}
		c.mu.Unlock()

		cctx, cancel := context.WithTimeout(ctx, openTimeout)
		reply, err := logsv1.NewHubClient(conn).Resume(cctx, &logsv1.ResumeRequest{Container: container, ContainerId: containerID, Host: host})
		cancel()
		if err == nil {
			if reply.GetTime() == nil {
				return time.Time{}, nil
			}
			return reply.GetTime().AsTime(), nil
		}
		if err := ctx.Err(); err != nil {
			return time.Time{}, err
		}
		switch status.Code(err) {
		case codes.Unavailable, codes.Canceled, codes.DeadlineExceeded:
			// The connection went away, or the hub did not answer in time:
			// ask again on a newer connection, never on this one.
			tried = gen
			continue
		}
		c.mu.Lock()
		first := !c.resumeNoted
		c.resumeNoted = true
		c.mu.Unlock()
		if first {
			c.say("hub at %s cannot say where to resume (%s); reading containers from the start", c.addr, status.Code(err))
		}
		return time.Time{}, nil
	}
}

// Close ends the link and releases everything. If the hub is connected it
// first waits up to 500 ms for it to confirm the kept lines; if not, it
// returns at once. Lines still kept are dropped.
func (c *Client) Close() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		connected := c.connected
		c.cond.Broadcast()
		c.mu.Unlock()
		if connected {
			t := time.NewTimer(closeGrace)
			select {
			case <-c.linkDone:
			case <-t.C:
			}
			t.Stop()
		}
		c.linkCancel()
		<-c.linkDone
		c.mu.Lock()
		c.lines, c.size = nil, 0
		c.cond.Broadcast()
		c.mu.Unlock()
	})
	<-c.linkDone
	return nil
}

func (c *Client) say(format string, args ...any) {
	fmt.Fprintf(c.errOut, "agent: "+format+"\n", args...)
}

// link is the goroutine that owns the connection.
func (c *Client) link() {
	defer func() {
		close(c.linkDone)
		c.wake() // a waiting Resume sees the link has ended
	}()
	for c.linkCtx.Err() == nil {
		c.mu.Lock()
		done := c.closed && len(c.lines) == 0
		c.mu.Unlock()
		if done {
			return
		}
		res := c.attempt(c.linkCtx)
		c.mu.Lock()
		c.connected = false
		c.conn = nil
		c.mu.Unlock()
		if c.linkCtx.Err() != nil {
			return
		}
		if res.final {
			// Trying again cannot help. onRefused runs first, so that whoever
			// is told can stop the program before any Send sees the error.
			c.onRefused()
			c.mu.Lock()
			c.refused = explain(c.addr, res.err)
			c.cond.Broadcast()
			c.mu.Unlock()
			return
		}
		// A refusal with nothing kept cannot be about a line, so it is an
		// ordinary failure with a wait: the loop never spins.
		if res.refused && c.dropRefused() {
			continue
		}
		if res.clean {
			c.mu.Lock()
			finished := c.closed && len(c.lines) == 0
			c.mu.Unlock()
			if finished {
				return
			}
			res.err = errors.New("the hub ended the stream")
		}
		if !c.lost {
			c.lost = true
			c.say("lost connection to hub at %s: %v; keeping lines and trying again", c.addr, res.err)
		}
		d := c.wait(c.failures)
		c.failures++
		t := time.NewTimer(d)
		select {
		case <-t.C:
		case <-c.linkCtx.Done():
		}
		t.Stop()
	}
}

// progress is called when the hub confirms a line, or at the opening ack when
// nothing is kept: the hub is working, so the wait starts again, and a
// "back" message follows a "lost" one.
func (c *Client) progress() {
	c.failures = 0
	if c.lost {
		c.lost = false
		c.say("connection to hub at %s is back", c.addr)
	}
}

// dropRefused drops the first unconfirmed line, which the hub refused, and
// says so once, without its text. It reports whether a line was kept to drop.
func (c *Client) dropRefused() bool {
	c.mu.Lock()
	if len(c.lines) == 0 {
		c.mu.Unlock()
		return false
	}
	e := c.lines[0]
	c.lines[0] = entry{}
	c.lines = c.lines[1:]
	c.size -= e.size
	c.cond.Broadcast()
	c.mu.Unlock()
	c.say("hub at %s refused a line of container %q; dropped it", c.addr, e.container)
	return true
}

type result struct {
	err     error
	final   bool // the hub refused the agent or its certificate: do not try again
	refused bool // the hub ended the stream with InvalidArgument after its opening ack
	clean   bool // the stream ended without an error
}

// dialOptions returns the connection options of one try, and a flag that is
// set when the hub's certificate was not the pinned one.
func (c *Client) dialOptions() ([]grpc.DialOption, *atomic.Bool) {
	opts := []grpc.DialOption{grpc.WithKeepaliveParams(keepalive.ClientParameters{
		Time: pingEvery, Timeout: pingTimeout, PermitWithoutStream: true})}
	badCert := &atomic.Bool{}
	if c.opt.fingerprint == "" {
		return append(opts, grpc.WithTransportCredentials(insecure.NewCredentials())), badCert
	}
	// The wrapper only notes the failure, and returns the pin's own error.
	cfg := enroll.PinnedConfig(c.opt.fingerprint)
	verify := cfg.VerifyConnection
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		err := verify(cs)
		if err != nil {
			badCert.Store(true)
		}
		return err
	}
	return append(opts, grpc.WithTransportCredentials(credentials.NewTLS(cfg)), grpc.WithPerRPCCredentials(keyCreds{c.opt.key})), badCert
}

// attempt makes one connection and runs it until it ends.
func (c *Client) attempt(ctx context.Context) result {
	actx, cancel := context.WithCancel(ctx)
	defer cancel()
	opts, badCert := c.dialOptions()
	// A fresh connection per try: gRPC's own reconnect wait would hide ours.
	conn, err := grpc.NewClient(c.addr, opts...)
	if err != nil {
		return result{err: err}
	}
	defer conn.Close()
	fail := func(err error) result {
		return result{err: err, final: badCert.Load() || status.Code(err) == codes.Unauthenticated}
	}

	timer := time.AfterFunc(openTimeout, cancel)
	defer timer.Stop()
	stream, err := logsv1.NewHubClient(conn).Deliver(actx)
	if err != nil {
		return fail(err)
	}
	ack, err := stream.Recv()
	if err != nil {
		return fail(err)
	}
	if !timer.Stop() {
		return result{err: errors.New("timed out waiting for the hub")}
	}
	if ack.GetLines() != 0 {
		return result{err: errors.New("the hub's first acknowledgement was not 0")}
	}

	c.mu.Lock()
	c.connSent, c.connAcked = 0, 0
	c.connected = true
	c.conn = conn
	c.connGen++
	empty := len(c.lines) == 0
	c.cond.Broadcast()
	c.mu.Unlock()
	if empty {
		c.progress()
	}

	sendDone := make(chan struct{})
	go func() {
		defer close(sendDone)
		c.sendLoop(actx, stream)
	}()
	defer func() {
		cancel()
		<-sendDone
	}()

	for {
		ack, err := stream.Recv()
		if err == io.EOF {
			return result{clean: true}
		}
		if err != nil {
			return result{err: err, refused: status.Code(err) == codes.InvalidArgument}
		}
		if err := c.confirm(ack.GetLines()); err != nil {
			return result{err: err}
		}
	}
}

// confirm drops the lines the hub has now confirmed, n counted from the start
// of the current stream.
func (c *Client) confirm(n uint64) error {
	c.mu.Lock()
	if n > uint64(c.connSent) {
		c.mu.Unlock()
		return fmt.Errorf("the hub confirmed %d lines but only %d were sent", n, c.connSent)
	}
	drop := int(n) - c.connAcked
	if drop <= 0 {
		c.mu.Unlock()
		return nil
	}
	for i := 0; i < drop; i++ {
		c.size -= c.lines[i].size
		c.lines[i] = entry{}
	}
	c.lines = c.lines[drop:]
	c.connAcked = int(n)
	c.cond.Broadcast()
	c.mu.Unlock()
	c.progress()
	return nil
}

// sendLoop sends the kept lines in order, from the oldest unconfirmed one,
// and waits for more. It is the only goroutine that calls Send on the stream.
// When the client is closed and every line is sent, it ends the sending side.
func (c *Client) sendLoop(ctx context.Context, stream logsv1.Hub_DeliverClient) {
	stop := context.AfterFunc(ctx, c.wake)
	defer stop()
	for {
		c.mu.Lock()
		for ctx.Err() == nil && c.connSent-c.connAcked >= len(c.lines) && !c.closed {
			c.cond.Wait()
		}
		if ctx.Err() != nil {
			c.mu.Unlock()
			return
		}
		if c.connSent-c.connAcked >= len(c.lines) {
			// Closed, and everything has been sent. Wait for the confirmations
			// before ending the stream, so the hub can still acknowledge.
			for ctx.Err() == nil && len(c.lines) > 0 {
				c.cond.Wait()
			}
			c.mu.Unlock()
			if ctx.Err() == nil {
				stream.CloseSend()
			}
			return
		}
		e := c.lines[c.connSent-c.connAcked]
		c.connSent++
		c.mu.Unlock()
		if err := stream.Send(e.line); err != nil {
			return // Recv reports why the stream ended
		}
	}
}

// Enroll swaps the secret of a join token for an agent key, over TLS to the
// hub whose certificate has the given fingerprint. Nothing is sent before the
// certificate matched. It gives up after 5 seconds or when ctx is done.
func Enroll(ctx context.Context, addr, fingerprint, tokenSecret, host string) (string, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(credentials.NewTLS(enroll.PinnedConfig(fingerprint))))
	if err != nil {
		return "", fmt.Errorf("cannot reach hub at %s: %w", addr, err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(ctx, connectTimeout)
	defer cancel()
	reply, err := logsv1.NewHubClient(conn).Enroll(ctx, &logsv1.EnrollRequest{TokenSecret: tokenSecret, Host: host})
	if err != nil {
		return "", explain(addr, err)
	}
	if reply.GetAgentKey() == "" {
		return "", fmt.Errorf("hub at %s gave no key", addr)
	}
	return reply.GetAgentKey(), nil
}
