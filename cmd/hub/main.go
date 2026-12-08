// Command hub receives log lines from agents over gRPC and prints them.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/samred-adebayo/logs-aggregator/internal/hub"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
)

const defaultAddr = "127.0.0.1:7070"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func parseFlags(args []string, stderr io.Writer) (addr string, err error) {
	fs := flag.NewFlagSet("hub", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintln(stderr, "usage: hub [-addr address]") }
	fs.StringVar(&addr, "addr", defaultAddr, "loopback address to listen on")
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return "", fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return addr, nil
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	addr, err := parseFlags(args, stderr)
	if err != nil {
		return 2
	}
	if !hub.IsLoopback(addr) {
		fmt.Fprintf(stderr, "hub: -addr %s is not a loopback address; the link is not encrypted yet\n", addr)
		return 2
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintf(stderr, "hub: %v\n", err)
		return 1
	}
	fmt.Fprintf(stderr, "hub: listening on %s\n", lis.Addr())
	if err := hub.Serve(ctx, lis, logline.NewPrinter(stdout), stderr); err != nil {
		fmt.Fprintf(stderr, "hub: %v\n", err)
		return 1
	}
	return 0
}
