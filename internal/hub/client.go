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
	"google.golang.org/grpc/credentials/insecure"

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

// Dial connects to the hub at addr and opens the stream. It gives up when
// ctx is done or after 5 seconds. onFail is called once, from Send, when the
// connection is lost while ctx is not done.
func Dial(ctx context.Context, addr string, onFail func()) (*Client, error) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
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
		return nil, fmt.Errorf("cannot reach hub at %s: %w", addr, r.err)
	}

	c := &Client{
		addr: addr, ctx: ctx, onFail: onFail, conn: conn, stream: r.s, cancel: cancel,
		closing: make(chan struct{}), finished: make(chan struct{}), watcherDone: make(chan struct{}),
	}
	go c.watch()
	return c, nil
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
