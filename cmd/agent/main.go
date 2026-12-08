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

func run(ctx context.Context, args []string, src watch.Source, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, "usage: agent [-hub address] [container-name-or-id]") }
	hubAddr := fs.String("hub", "", "send lines to the hub at this loopback address instead of printing them")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 1 {
		fs.Usage()
		return 2
	}

	var sink logline.Sink
	runCtx := ctx
	var client *hub.Client
	if *hubAddr != "" {
		if !hub.IsLoopback(*hubAddr) {
			fmt.Fprintf(stderr, "agent: -hub %s is not a loopback address; the link is not encrypted yet\n", *hubAddr)
			return 2
		}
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
