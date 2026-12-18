package hub

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/samred-adebayo/logs-aggregator/internal/enroll"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/proto/logsv1"
)

// Agents is what the hub asks of its store about agents (ADR 0036). Both
// methods take hashes, never a secret.
type Agents interface {
	// Enroll spends the token and adds an agent for host, or returns one of
	// the enroll refusal errors.
	Enroll(ctx context.Context, tokenHash, keyHash []byte, host string, now time.Time) error
	// AgentHost returns the host of the agent with this key hash, or
	// enroll.ErrKeyUnknown or enroll.ErrRevoked.
	AgentHost(ctx context.Context, keyHash []byte) (string, error)
}

// Positions is what the hub asks of its store to answer Resume (ADR 0046).
type Positions interface {
	// Latest returns the time of the newest line of container on host, but only
	// when that line has containerID.
	Latest(ctx context.Context, host, container, containerID string) (time.Time, bool, error)
}

// Server receives the lines agents push and hands them to a sink, and says
// where an agent can resume reading a container (Resume). With agents set (the
// TLS link), it also checks each agent's key and enrols new agents.
type Server struct {
	logsv1.UnimplementedHubServer
	sink      logline.Sink
	errOut    io.Writer
	agents    Agents
	positions Positions
	stopping  atomic.Bool
}

// bearerKey returns the agent key from the authorization metadata, or "" when
// there is none. A missing key is then the same case as a wrong one.
func bearerKey(ctx context.Context) string {
	md, _ := metadata.FromIncomingContext(ctx)
	v := md.Get("authorization")
	if len(v) == 0 {
		return ""
	}
	return strings.TrimPrefix(v[0], "Bearer ")
}

func peerAddr(ctx context.Context) string {
	if p, ok := peer.FromContext(ctx); ok && p.Addr != nil {
		return p.Addr.String()
	}
	return "unknown address"
}

// refuse writes the hub's one message about a refused agent, unless the hub is
// stopping, and returns the status to send back.
func (s *Server) refuse(ctx context.Context, code codes.Code, err error) error {
	if !s.stopping.Load() && ctx.Err() == nil {
		fmt.Fprintf(s.errOut, "hub: refused agent at %s: %v\n", peerAddr(ctx), err)
	}
	return status.Error(code, err.Error())
}

// internal reports a store failure to the hub's own output and tells the
// agent only that it was internal.
func (s *Server) internal(ctx context.Context, err error) error {
	if s.stopping.Load() || ctx.Err() != nil {
		return status.Error(codes.Unavailable, "hub is stopping")
	}
	fmt.Fprintf(s.errOut, "hub: agent check: %v\n", err)
	return status.Error(codes.Internal, "internal error")
}

// Enroll swaps a join token for an agent key. Without TLS it gives out none.
func (s *Server) Enroll(ctx context.Context, req *logsv1.EnrollRequest) (*logsv1.EnrollReply, error) {
	if s.agents == nil {
		return nil, status.Error(codes.FailedPrecondition, "this hub's link is not encrypted, so it gives out no keys")
	}
	if err := enroll.ValidHost(req.GetHost()); err != nil {
		return nil, s.refuse(ctx, codes.InvalidArgument, err)
	}
	key, err := enroll.NewKey()
	if err != nil {
		return nil, s.internal(ctx, err)
	}
	err = s.agents.Enroll(ctx, enroll.Hash(req.GetTokenSecret()), enroll.Hash(key), req.GetHost(), time.Now())
	switch {
	case err == nil:
		fmt.Fprintf(s.errOut, "hub: enrolled agent for host %q\n", req.GetHost())
		return &logsv1.EnrollReply{AgentKey: key}, nil
	case errors.Is(err, enroll.ErrHostTaken):
		return nil, s.refuse(ctx, codes.AlreadyExists, err)
	case errors.Is(err, enroll.ErrTokenUnknown), errors.Is(err, enroll.ErrTokenUsed), errors.Is(err, enroll.ErrTokenExpired):
		return nil, s.refuse(ctx, codes.Unauthenticated, err)
	}
	return nil, s.internal(ctx, err)
}

// authenticate finds the host of the agent that opened the stream.
func (s *Server) authenticate(ctx context.Context) (string, error) {
	host, err := s.agents.AgentHost(ctx, enroll.Hash(bearerKey(ctx)))
	switch {
	case err == nil:
		return host, nil
	case errors.Is(err, enroll.ErrKeyUnknown), errors.Is(err, enroll.ErrRevoked):
		return "", s.refuse(ctx, codes.Unauthenticated, err)
	}
	return "", s.internal(ctx, err)
}

// Resume says the time of the newest line the hub holds of one container, when
// that line has the container ID asked for. Over TLS it checks the agent's key
// first and uses the enrolled host, never the request's. An unset time means
// "read from the start".
func (s *Server) Resume(ctx context.Context, req *logsv1.ResumeRequest) (*logsv1.ResumeReply, error) {
	host := req.GetHost()
	if s.agents != nil {
		h, err := s.authenticate(ctx)
		if err != nil {
			return nil, err
		}
		host = h
	}
	if s.positions == nil {
		return nil, status.Error(codes.Unimplemented, "this hub cannot say where to resume")
	}
	if req.GetContainer() == "" || req.GetContainerId() == "" {
		return &logsv1.ResumeReply{}, nil
	}
	t, ok, err := s.positions.Latest(ctx, host, req.GetContainer(), req.GetContainerId())
	if err != nil {
		if s.stopping.Load() || ctx.Err() != nil {
			return nil, status.Error(codes.Unavailable, "hub is stopping")
		}
		fmt.Fprintf(s.errOut, "hub: resume: %v\n", err)
		return nil, status.Error(codes.Internal, "internal error")
	}
	if !ok {
		return &logsv1.ResumeReply{}, nil
	}
	return &logsv1.ResumeReply{Time: timestamppb.New(t)}, nil
}

// Push receives one agent's lines until it ends its stream. It is for agents
// that do not ask for acknowledgements; it never says what was stored. With
// TLS it first checks the agent's key, sends an empty header to say
// "accepted", and sets the agent's host on every line.
func (s *Server) Push(stream logsv1.Hub_PushServer) error {
	host := ""
	if s.agents != nil {
		h, err := s.authenticate(stream.Context())
		if err != nil {
			return err
		}
		host = h
		if err := stream.SendHeader(metadata.MD{}); err != nil {
			return err
		}
	}
	for {
		p, err := stream.Recv()
		if err == io.EOF {
			return stream.SendAndClose(&logsv1.PushReply{})
		}
		if err != nil {
			if !s.stopping.Load() {
				fmt.Fprintf(s.errOut, "hub: agent stream ended: %v\n", err)
			}
			return err
		}
		l, err := FromProto(p)
		if err != nil {
			return status.Errorf(codes.InvalidArgument, "%v", err)
		}
		if s.agents != nil {
			l.Host = host
		}
		if err := s.sink.Send(l); err != nil {
			return status.Errorf(codes.Internal, "%v", err)
		}
	}
}

// Deliver receives one agent's lines and acknowledges them (ADR 0035). With
// TLS it first checks the agent's key, as Push does, and sets the agent's host
// on every line; a refused agent gets its status and no ack. It then sends
// Ack{0}, which says the stream is accepted. After each line is stored, or is
// recognised as a repeat by the sink, the count of handled lines goes up, and
// one goroutine sends the latest count, so a busy stream gets fewer acks than
// lines. Before the handler returns, that goroutine is stopped and waited
// for, and the final count is sent if it is higher than the last one that went
// out, so the agent knows which line a failure is about. Only that goroutine
// and then the handler call Send on the stream.
//
// A line that does not convert, or that the sink refuses with
// logline.ErrRefused, ends the stream with InvalidArgument; any other sink
// failure ends it with Internal.
func (s *Server) Deliver(stream logsv1.Hub_DeliverServer) error {
	host := ""
	if s.agents != nil {
		h, err := s.authenticate(stream.Context())
		if err != nil {
			return err
		}
		host = h
	}
	if err := stream.Send(&logsv1.Ack{Lines: 0}); err != nil {
		return err
	}
	var handled atomic.Uint64
	notify := make(chan struct{}, 1)
	stop := make(chan struct{})
	done := make(chan struct{})
	var sent uint64 // written by the ack goroutine, then read by finish after <-done
	go func() {
		defer close(done)
		for {
			select {
			case <-notify:
			case <-stop:
				return
			}
			if n := handled.Load(); n > sent {
				if err := stream.Send(&logsv1.Ack{Lines: n}); err != nil {
					return
				}
				sent = n
			}
		}
	}()
	finish := func(err error) error {
		close(stop)
		<-done
		if n := handled.Load(); n > sent {
			stream.Send(&logsv1.Ack{Lines: n}) // best effort: the stream may be gone
		}
		return err
	}
	for {
		p, err := stream.Recv()
		if err == io.EOF {
			return finish(nil)
		}
		if err != nil {
			if !s.stopping.Load() {
				fmt.Fprintf(s.errOut, "hub: agent stream ended: %v\n", err)
			}
			return finish(err)
		}
		l, err := FromProto(p)
		if err != nil {
			return finish(status.Errorf(codes.InvalidArgument, "%v", err))
		}
		if s.agents != nil {
			l.Host = host
		}
		if err := s.sink.Send(l); err != nil {
			code := codes.Internal
			if errors.Is(err, logline.ErrRefused) {
				code = codes.InvalidArgument
			}
			return finish(status.Errorf(code, "%v", err))
		}
		handled.Add(1)
		select {
		case notify <- struct{}{}:
		default:
		}
	}
}

// Serve serves lis until ctx is cancelled, handing every received line to
// sink and writing stream problems to errOut. It stops open agent streams
// at once instead of waiting for them. It returns nil after a cancel.
func Serve(ctx context.Context, lis net.Listener, sink logline.Sink, errOut io.Writer) error {
	p, _ := sink.(Positions)
	return serve(ctx, lis, &Server{sink: sink, errOut: errOut, positions: p})
}

// ServeTLS is Serve over TLS 1.3 with the hub's certificate. Every Push and
// Deliver needs the key of an agent that agents knows, and Enroll gives keys out.
func ServeTLS(ctx context.Context, lis net.Listener, cert tls.Certificate, agents Agents, sink logline.Sink, errOut io.Writer) error {
	creds := credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13})
	p, _ := sink.(Positions)
	return serve(ctx, lis, &Server{sink: sink, errOut: errOut, agents: agents, positions: p}, grpc.Creds(creds))
}

func serve(ctx context.Context, lis net.Listener, s *Server, opts ...grpc.ServerOption) error {
	// Agents ping every 30 s (see the client); the default policy would
	// disconnect any client that pings more often than every 5 minutes. The
	// message limit stays at gRPC's 4 MiB, because Enroll needs no key.
	opts = append(opts, grpc.KeepaliveEnforcementPolicy(keepalive.EnforcementPolicy{
		MinTime:             10 * time.Second,
		PermitWithoutStream: true,
	}))
	srv := grpc.NewServer(opts...)
	logsv1.RegisterHubServer(srv, s)

	done := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-ctx.Done():
			s.stopping.Store(true)
			srv.Stop()
		case <-done:
		}
	}()
	err := srv.Serve(lis)
	close(done)
	<-watcherDone
	if ctx.Err() != nil {
		return nil
	}
	return err
}
