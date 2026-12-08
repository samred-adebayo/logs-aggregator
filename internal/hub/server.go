package hub

import (
	"context"
	"fmt"
	"io"
	"net"
	"sync/atomic"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/proto/logsv1"
)

// Server receives the lines agents push and hands them to a sink.
type Server struct {
	logsv1.UnimplementedHubServer
	sink     logline.Sink
	errOut   io.Writer
	stopping atomic.Bool
}

// Push receives one agent's lines until it ends its stream.
func (s *Server) Push(stream logsv1.Hub_PushServer) error {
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
		if err := s.sink.Send(l); err != nil {
			return status.Errorf(codes.Internal, "%v", err)
		}
	}
}

// Serve serves lis until ctx is cancelled, handing every received line to
// sink and writing stream problems to errOut. It stops open agent streams
// at once instead of waiting for them. It returns nil after a cancel.
func Serve(ctx context.Context, lis net.Listener, sink logline.Sink, errOut io.Writer) error {
	s := &Server{sink: sink, errOut: errOut}
	srv := grpc.NewServer()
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
