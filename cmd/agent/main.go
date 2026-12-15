// Command agent follows the logs of every container, or of one, and prints
// them, or with -hub sends them to a hub.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/samred-adebayo/logs-aggregator/internal/dockerlogs"
	"github.com/samred-adebayo/logs-aggregator/internal/follow"
	"github.com/samred-adebayo/logs-aggregator/internal/hub"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/watch"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)

	src, err := dockerlogs.New()
	if err != nil {
		stop()
		fmt.Fprintf(os.Stderr, "agent: %v\n", err)
		os.Exit(1)
	}
	code := run(ctx, os.Args[1:], src, os.Stdout, os.Stderr)
	src.Close()
	stop()
	os.Exit(code)
}

// source is what the agent reads from Docker: logs and container info, and
// the name of the daemon.
type source interface {
	watch.Source
	// DaemonName returns the name the Docker daemon gives itself.
	DaemonName(ctx context.Context) (string, error)
}

// hostSink sets the host on every line and forwards it.
type hostSink struct {
	host string
	next logline.Sink
}

func (h hostSink) Send(l logline.Line) error {
	l.Host = h.host
	return h.next.Send(l)
}

func run(ctx context.Context, args []string, src source, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, "usage: agent [-hub address] [-host name] [container-name-or-id]") }
	hubAddr := fs.String("hub", "", "send lines to the hub at this loopback address instead of printing them")
	hostName := fs.String("host", "", "name of this Docker host, sent on every line (default: the Docker daemon's name)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 1 {
		fs.Usage()
		return 2
	}

	if *hubAddr != "" && !hub.IsLoopback(*hubAddr) {
		fmt.Fprintf(stderr, "agent: -hub %s is not a loopback address; the link is not encrypted yet\n", *hubAddr)
		return 2
	}

	// The host is asked of the daemon once, and only when -host is not given.
	host := *hostName
	if host == "" {
		n, err := src.DaemonName(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "agent: docker system info: %v\n", err)
			return 1
		}
		host = n
	}

	var sink logline.Sink
	runCtx := ctx
	var client *hub.Client
	if *hubAddr != "" {
		var cancel context.CancelFunc
		runCtx, cancel = context.WithCancel(ctx)
		defer cancel()
		c, err := hub.Dial(ctx, *hubAddr, cancel)
		if err != nil {
			if ctx.Err() != nil {
				return 0
			}
			fmt.Fprintf(stderr, "agent: %v\n", err)
			return 1
		}
		client = c
		sink = c
	} else {
		sink = logline.NewPrinter(stdout)
	}
	sink = hostSink{host: host, next: sink}

	var err error
	if fs.NArg() == 0 {
		err = watch.Run(runCtx, src, sink, stdout, stderr)
	} else {
		err = follow.Follow(runCtx, src, fs.Arg(0), sink, stdout)
	}

	if client != nil {
		if ctx.Err() != nil {
			client.Close()
			return 0
		}
		if lost := client.Err(); lost != nil {
			client.Close()
			fmt.Fprintf(stderr, "agent: %v\n", lost)
			return 1
		}
		if cerr := client.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		fmt.Fprintf(stderr, "agent: %v\n", err)
		return 1
	}
	return 0
}
