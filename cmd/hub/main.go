// Command hub receives log lines from agents over gRPC and stores them, serves them as a JSON API on a
// second loopback address (-web), and `hub query` reads them back.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/samred-adebayo/logs-aggregator/internal/hub"
	"github.com/samred-adebayo/logs-aggregator/internal/logline"
	"github.com/samred-adebayo/logs-aggregator/internal/store"
	"github.com/samred-adebayo/logs-aggregator/internal/webapi"
)

const (
	defaultAddr = "127.0.0.1:7070"
	defaultWeb  = "127.0.0.1:7071"
	defaultDB   = "logs.db"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func parseFlags(args []string, stderr io.Writer) (addr, web, db string, err error) {
	fs := flag.NewFlagSet("hub", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: hub [-addr address] [-web address] [-db path]")
		fmt.Fprintln(stderr, "usage: hub query -container name [-host name] [-since time] [-n count] [-db path]")
	}
	fs.StringVar(&addr, "addr", defaultAddr, "loopback address to listen on")
	fs.StringVar(&web, "web", defaultWeb, "loopback address of the JSON API")
	fs.StringVar(&db, "db", defaultDB, "path of the SQLite store")
	if err := fs.Parse(args); err != nil {
		return "", "", "", err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return "", "", "", fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return addr, web, db, nil
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "query" {
		return runQuery(ctx, args[1:], stdout, stderr)
	}
	addr, web, db, err := parseFlags(args, stderr)
	if err != nil {
		return 2
	}
	if !hub.IsLoopback(addr) {
		fmt.Fprintf(stderr, "hub: -addr %s is not a loopback address; the link is not encrypted yet\n", addr)
		return 2
	}
	if !hub.IsLoopback(web) {
		fmt.Fprintf(stderr, "hub: -web %s is not a loopback address; the page has no login yet\n", web)
		return 2
	}
	st, err := store.Open(db)
	if err != nil {
		fmt.Fprintf(stderr, "hub: %v\n", err)
		return 1
	}
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		fmt.Fprintf(stderr, "hub: %v\n", err)
		st.Close()
		return 1
	}
	webLis, err := net.Listen("tcp", web)
	if err != nil {
		fmt.Fprintf(stderr, "hub: %v\n", err)
		lis.Close()
		st.Close()
		return 1
	}
	fmt.Fprintf(stderr, "hub: listening on %s\nhub: web API on http://%s\n", lis.Addr(), webLis.Addr())

	// Both servers run until ctx is done; if one fails, stop the other.
	sctx, stopServers := context.WithCancel(ctx)
	defer stopServers()
	var wg sync.WaitGroup
	var mu sync.Mutex
	code := 0
	finish := func(err error) {
		if err != nil {
			mu.Lock()
			fmt.Fprintf(stderr, "hub: %v\n", err)
			code = 1
			mu.Unlock()
		}
		stopServers()
	}
	wg.Add(2)
	go func() { defer wg.Done(); finish(hub.Serve(sctx, lis, st, stderr)) }()
	go func() { defer wg.Done(); finish(webapi.Serve(sctx, webLis, st, stderr)) }()
	wg.Wait()
	if err := st.Close(); err != nil {
		fmt.Fprintf(stderr, "hub: %v\n", err)
		code = 1
	}
	return code
}

func runQuery(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	var container, host, sinceStr, db string
	var n int
	fs := flag.NewFlagSet("hub query", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: hub query -container name [-host name] [-since time] [-n count] [-db path]")
	}
	fs.StringVar(&container, "container", "", "container name (required)")
	fs.StringVar(&host, "host", "", "only lines from this host (default: every host)")
	fs.StringVar(&sinceStr, "since", "", "only lines at or after this RFC 3339 time (default: no bound)")
	fs.IntVar(&n, "n", 100, "number of lines, at least 1")
	fs.StringVar(&db, "db", defaultDB, "path of the SQLite store")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	bad := func(format string, a ...any) int {
		fmt.Fprintf(stderr, "hub query: "+format+"\n", a...)
		fs.Usage()
		return 2
	}
	if fs.NArg() > 0 {
		return bad("unexpected argument %q", fs.Arg(0))
	}
	if container == "" {
		return bad("-container is required")
	}
	var since time.Time
	if sinceStr != "" {
		var err error
		if since, err = time.Parse(time.RFC3339Nano, sinceStr); err != nil {
			return bad("-since: %v", err)
		}
	}
	if n < 1 {
		return bad("-n must be at least 1, got %d", n)
	}
	if _, err := os.Stat(db); errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(stderr, "hub query: no store at %s\n", db)
		return 1
	}
	st, err := store.Open(db)
	if err != nil {
		fmt.Fprintf(stderr, "hub query: %v\n", err)
		return 1
	}
	lines, err := st.Last(ctx, host, container, since, n)
	if err == nil {
		for _, l := range lines {
			if _, err = stdout.Write(logline.Format(l)); err != nil {
				break
			}
		}
	}
	if cerr := st.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		fmt.Fprintf(stderr, "hub query: %v\n", err)
		return 1
	}
	return 0
}
