package hub

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"github.com/samred-adebayo/logs-aggregator/internal/enroll"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/proto/logsv1"
)

const (
	connectTimeout = 5 * time.Second
	closeGrace     = 500 * time.Millisecond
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

// Client sends lines to a hub on one long-lived stream. It is a
// logline.Sink.
type Client struct {
	addr   string
	ctx    context.Context
	onFail func()
	conn   *grpc.ClientConn
	stream logsv1.Hub_PushClient
	cancel context.CancelFunc // cancels the stream

	sendMu sync.Mutex // serialises use of stream

	errMu sync.Mutex
	err   error

	closing     chan struct{}
	finished    chan struct{} // closed when Close is done with the stream
	closeOnce   sync.Once
	finishOnce  sync.Once
	watcherDone chan struct{}
}

// Dial connects to the hub at addr over plaintext and opens the stream. It
// gives up when ctx is done or after 5 seconds. onFail is called once, from
// Send, when the connection is lost while ctx is not done.
func Dial(ctx context.Context, addr string, onFail func()) (*Client, error) {
	return dial(ctx, addr, insecure.NewCredentials(), nil, onFail)
}

// keyCreds sends the agent's key with every call. It refuses to do so
// without TLS.
type keyCreds struct{ key string }

func (k keyCreds) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + k.key}, nil
}

func (keyCreds) RequireTransportSecurity() bool { return true }

// DialTLS is Dial over TLS to the hub whose certificate has the given
// fingerprint, as the agent with the given key. It returns once the hub has
// accepted the key, or the reason it refused it.
func DialTLS(ctx context.Context, addr, fingerprint, key string, onFail func()) (*Client, error) {
	return dial(ctx, addr, credentials.NewTLS(enroll.PinnedConfig(fingerprint)), keyCreds{key}, onFail)
}

// explain turns an error from the hub into the sentence the agent prints.
func explain(addr string, err error) error {
	switch status.Code(err) {
	case codes.Unauthenticated, codes.AlreadyExists, codes.InvalidArgument, codes.FailedPrecondition:
		return fmt.Errorf("hub at %s refused this agent: %s", addr, status.Convert(err).Message())
	}
	return fmt.Errorf("cannot reach hub at %s: %w", addr, err)
}

func dial(ctx context.Context, addr string, tc credentials.TransportCredentials, perRPC credentials.PerRPCCredentials, onFail func()) (*Client, error) {
	opts := []grpc.DialOption{grpc.WithTransportCredentials(tc)}
	if perRPC != nil {
		opts = append(opts, grpc.WithPerRPCCredentials(perRPC))
	}
	conn, err := grpc.NewClient(addr, opts...)
	if err != nil {
		return nil, fmt.Errorf("cannot reach hub at %s: %w", addr, err)
	}
	streamCtx, cancel := context.WithCancel(context.Background())

	type result struct {
		s   logsv1.Hub_PushClient
		err error
	}
	res := make(chan result, 1)
	go func() {
		s, err := logsv1.NewHubClient(conn).Push(streamCtx)
		if err == nil && perRPC != nil {
			// A TLS hub sends an empty header once it accepts the key; a
			// refusal ends the stream without one, and its status comes from
			// the receive.
			md, herr := s.Header()
			if herr != nil || md == nil {
				_, rerr := s.CloseAndRecv()
				if rerr == nil {
					rerr = herr
				}
				if rerr == nil {
					rerr = errors.New("hub closed the stream")
				}
				err = rerr
			}
		}
		res <- result{s, err}
	}()
	timer := time.NewTimer(connectTimeout)
	defer timer.Stop()
	var r result
	select {
	case r = <-res:
	case <-ctx.Done():
		r.err = ctx.Err()
	case <-timer.C:
		r.err = errors.New("timed out")
	}
	if r.err != nil {
		cancel()
		conn.Close()
		return nil, explain(addr, r.err)
	}

	c := &Client{
		addr: addr, ctx: ctx, onFail: onFail, conn: conn, stream: r.s, cancel: cancel,
		closing: make(chan struct{}), finished: make(chan struct{}), watcherDone: make(chan struct{}),
	}
	go c.watch()
	return c, nil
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

// watch cancels the stream closeGrace after ctx is done or Close is called,
// which unblocks a Send stuck on flow control.
func (c *Client) watch() {
	defer close(c.watcherDone)
	select {
	case <-c.ctx.Done():
	case <-c.closing:
	}
	t := time.NewTimer(closeGrace)
	defer t.Stop()
	select {
	case <-t.C:
		c.cancel()
	case <-c.finished:
	}
}

func (c *Client) setErr(err error) {
	c.errMu.Lock()
	c.err = err
	c.errMu.Unlock()
}

// Err returns the error recorded when the connection was lost, or nil.
func (c *Client) Err() error {
	c.errMu.Lock()
	defer c.errMu.Unlock()
	return c.err
}

// Send sends one line. After a failure it keeps returning that error.
func (c *Client) Send(l logline.Line) error {
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	if err := c.Err(); err != nil {
		return err
	}
	err := c.stream.Send(ToProto(l))
	if err == nil {
		return nil
	}
	if err == io.EOF {
		_, err = c.stream.CloseAndRecv()
		if err == nil {
			err = io.EOF
		}
	}
	if c.ctx.Err() != nil {
		return err
	}
	err = fmt.Errorf("lost connection to hub at %s: %w", c.addr, err)
	c.setErr(err)
	c.onFail()
	return err
}

// Close ends the stream, waits for the hub to confirm, and releases the
// connection. When Send is blocked, it is unblocked within the grace period.
func (c *Client) Close() error {
	c.closeOnce.Do(func() { close(c.closing) })
	c.sendMu.Lock()
	var err error
	if c.Err() == nil {
		_, err = c.stream.CloseAndRecv()
	}
	c.sendMu.Unlock()
	c.finishOnce.Do(func() { close(c.finished) })
	c.cancel()
	c.conn.Close()
	<-c.watcherDone
	if err != nil {
		return fmt.Errorf("hub at %s: %w", c.addr, err)
	}
	return nil
}
