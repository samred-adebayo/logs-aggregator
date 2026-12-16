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
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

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

// Server receives the lines agents push and hands them to a sink. With agents
// set (the TLS link), it also checks each agent's key and enrols new agents.
type Server struct {
	logsv1.UnimplementedHubServer
	sink     logline.Sink
	errOut   io.Writer
	agents   Agents
	stopping atomic.Bool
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

// Push receives one agent's lines until it ends its stream. With TLS it first
// checks the agent's key, sends an empty header to say "accepted", and sets
// the agent's host on every line.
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

// Serve serves lis until ctx is cancelled, handing every received line to
// sink and writing stream problems to errOut. It stops open agent streams
// at once instead of waiting for them. It returns nil after a cancel.
func Serve(ctx context.Context, lis net.Listener, sink logline.Sink, errOut io.Writer) error {
	return serve(ctx, lis, &Server{sink: sink, errOut: errOut})
}

// ServeTLS is Serve over TLS 1.3 with the hub's certificate. Every Push needs
// the key of an agent that agents knows, and Enroll gives keys out.
func ServeTLS(ctx context.Context, lis net.Listener, cert tls.Certificate, agents Agents, sink logline.Sink, errOut io.Writer) error {
	creds := credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13})
	return serve(ctx, lis, &Server{sink: sink, errOut: errOut, agents: agents}, grpc.Creds(creds))
}

func serve(ctx context.Context, lis net.Listener, s *Server, opts ...grpc.ServerOption) error {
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
