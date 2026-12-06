// Command agent follows one container's logs and prints them.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/samred-adebayo/logs-aggregator/internal/dockerlogs"
	"github.com/samred-adebayo/logs-aggregator/internal/follow"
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

func run(ctx context.Context, args []string, src follow.LogSource, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: agent <container-name-or-id>")
		return 2
	}
	if err := follow.Follow(ctx, src, args[0], stdout); err != nil {
		fmt.Fprintf(stderr, "agent: %v\n", err)
		return 1
	}
	return 0
}
